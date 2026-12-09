package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/backup"
	"kedgr/internal/deploy"
	"kedgr/internal/state"
)

// The fixed answers of the transfer routes.
const (
	notParkedSource  = "the environment is not stopped for a move on this server"
	volumeNotListed  = "the volume is not part of the move"
	exportFailed     = "the copy could not be made"
	archiveFailed    = "the volume could not be archived"
	archivesDisabled = "volume archives are unavailable on this agent"
	volumeReplaced   = "the volume is not the one the move recorded: put the original volume back, or run kedgr migrate --abort"
)

// parkedSource reads the environment's move and answers with a refusal unless it is parked on this, its source, server.
func (rt *routeRuntime) parkedSource(call routeCall) (state.Handoff, bool) {
	h, ok, err := rt.d.Store.Handoff(call.r.Context())
	if err != nil {
		writeError(call.w, 503, "state_unavailable", "state unavailable")
		return state.Handoff{}, false
	}
	if !ok || h.Phase != state.HandoffParked || h.Side != state.HandoffSource {
		writeError(call.w, 409, "conflict", notParkedSource)
		return state.Handoff{}, false
	}
	return h, true
}

// handleHandoffState is GET handoff/state on a parked source: a snapshot of the state, taken beside it, recorded as an
// export of this move with its SHA-256 and size, then streamed with the ID of the key it is sealed with. Only a copy the
// source recorded can later be accepted as the one the target installed.
func (rt *routeRuntime) handleHandoffState(call routeCall) {
	w, ctx, d := call.w, call.r.Context(), rt.d
	if _, ok := rt.soleHost(call); !ok {
		return
	}
	h, ok := rt.parkedSource(call)
	if !ok {
		return
	}
	dir, err := os.MkdirTemp(d.StateDir, "snapshot-")
	if err != nil {
		writeError(w, 503, "unavailable", exportFailed)
		return
	}
	defer os.RemoveAll(dir) //nolint:errcheck // The response is decided; this removes the temporary copy.
	path := filepath.Join(dir, "state.db")
	keyID, err := d.Store.Snapshot(ctx, path)
	if err != nil {
		writeError(w, 503, "unavailable", exportFailed)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		writeError(w, 503, "unavailable", exportFailed)
		return
	}
	defer f.Close()
	sum := sha256.New()
	size, err := io.Copy(sum, f)
	if err != nil {
		writeError(w, 503, "unavailable", exportFailed)
		return
	}
	digest := hex.EncodeToString(sum.Sum(nil))
	if err = d.Store.RecordExport(ctx, h.Attempt, state.HandoffExport{Kind: "state", SHA256: digest, Size: size}); err != nil {
		writeHandoffStepError(w, err)
		return
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		writeError(w, 503, "unavailable", exportFailed)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set(api.HandoffKeyIDHeader, keyID)
	w.Header().Set(api.HandoffSHA256Header, digest)
	w.WriteHeader(http.StatusOK)
	if n, err := io.Copy(w, f); err != nil || n != size {
		// The client sees a body shorter than its length, never a complete one.
		panic(http.ErrAbortHandler)
	}
}

// handleHandoffArchive is GET handoff/volumes/{name}/archive on a parked source: the recorded volume's archive, streamed as
// the helper writes it. Only a complete, error-free archive is recorded as an export of this move, after its last byte. A
// failure once bytes have gone out cuts the response, so the client never takes a partial archive for a whole one.
func (rt *routeRuntime) handleHandoffArchive(call routeCall) {
	w, ctx, d := call.w, call.r.Context(), rt.d
	name := call.rest[2]
	sole, ok := rt.soleHost(call)
	if !ok {
		return
	}
	h, ok := rt.parkedSource(call)
	if !ok {
		return
	}
	vol, ok := rt.recordedVolume(call, name)
	if !ok {
		return
	}
	archiver := rt.archiver(sole)
	if archiver == nil {
		writeError(w, 503, "unavailable", archivesDisabled)
		return
	}
	// The name alone does not prove the volume: one replaced since the park would be streamed and recorded as the move's.
	intact, err := d.HandoffVolumeIntact(ctx, vol)
	if err != nil {
		writeError(w, 503, "unavailable", archiveFailed)
		return
	}
	if !intact {
		writeError(w, 409, "conflict", volumeReplaced)
		return
	}
	// The download is the runtime's, as an import is: shutdown cuts its write, stops its helper and joins it before the
	// store closes (council-b F4).
	t, err := rt.transfers.reserve()
	if err != nil {
		writeError(w, 503, "unavailable", errAgentStopping)
		return
	}
	defer t.done()
	archiveCtx, stopArchive := context.WithCancel(ctx)
	defer stopArchive()
	fw := &flushingWriter{w: w, rc: http.NewResponseController(w)}
	defer fw.finish()
	defer context.AfterFunc(t.ctx, func() {
		stopArchive()
		fw.cut()
	})()
	w.Header().Set("Content-Type", "application/octet-stream")
	sum := sha256.New()
	out := &countingWriter{w: io.MultiWriter(fw, sum)}
	_, err = archiver.Archive(archiveCtx, vol.Name, out)
	if err == nil {
		err = d.Store.RecordExport(ctx, h.Attempt, state.HandoffExport{Kind: "volume", Name: vol.Name, SHA256: hex.EncodeToString(sum.Sum(nil)), Size: out.n})
	}
	if err != nil {
		if out.n == 0 {
			w.Header().Set("Content-Type", "application/json")
			writeError(w, 503, "unavailable", archiveFailed)
			return
		}
		// The client sees a chunked body cut before its end, never a complete one.
		panic(http.ErrAbortHandler)
	}
}

// flushingWriter sends each write to the client at once, so an archive streams as the helper writes it and a slow volume
// still shows progress. Each write must reach the client within importIdle: a client that stops reading fails the write
// instead of holding the handler, its helper and the store. cut fails the write in flight and every later one at once.
type flushingWriter struct {
	w  io.Writer
	rc *http.ResponseController
	// mu orders the deadline changes, and keeps cut from touching the response once the handler finished with it.
	mu            sync.Mutex
	stopped, done bool
}

func (f *flushingWriter) Write(p []byte) (int, error) {
	f.mu.Lock()
	err := errTransfersClosed
	if !f.stopped {
		err = f.rc.SetWriteDeadline(time.Now().Add(importIdle))
	}
	f.mu.Unlock()
	if err != nil {
		return 0, err
	}
	n, err := f.w.Write(p)
	if err == nil {
		err = f.rc.Flush()
	}
	return n, err
}

// cut fails the write in flight and every later one, for a shutdown. It does nothing once the handler finished.
func (f *flushingWriter) cut() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.done {
		return
	}
	f.stopped = true
	_ = f.rc.SetWriteDeadline(time.Now()) //nolint:errcheck // Every write set a deadline first, so the connection takes one; the archive's context is cancelled too.
}

// finish ends the writer's use of the response before the handler returns. An uncut writer clears its deadline, so a later
// request on the same connection does not inherit it; a cut one keeps it, so the server's last writes fail at once.
func (f *flushingWriter) finish() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.done = true
	if !f.stopped {
		_ = f.rc.SetWriteDeadline(time.Time{}) //nolint:errcheck // Clearing can only fail where setting failed, which failed the archive's first write.
	}
}

// recordedVolume is the move's recorded volume of that name, or a refusal.
func (rt *routeRuntime) recordedVolume(call routeCall, name string) (state.HandoffVolume, bool) {
	vols, err := rt.d.Store.HandoffVolumes(call.r.Context())
	if err != nil {
		writeError(call.w, 503, "state_unavailable", "state unavailable")
		return state.HandoffVolume{}, false
	}
	for _, v := range vols {
		if v.Name == name {
			return v, true
		}
	}
	writeError(call.w, 404, "not_found", volumeNotListed)
	return state.HandoffVolume{}, false
}

// archiver is the helper that reads and fills a move's volumes on sole, the Host SoleHost returned, or nil on an agent
// without backups or a Host that cannot run the helper's containers. It is the agent's Archiver on sole's Docker
// (archiverOn), so the move's volumes are read and filled on the Host that was checked (plan section 2.7).
func (rt *routeRuntime) archiver(sole deploy.Host) *backup.Archiver {
	host, ok := sole.(backup.ArchiverEngine)
	if !ok || rt.backups == nil || rt.backups.Runner == nil {
		return nil
	}
	return rt.backups.archiverOn(host)
}

// writeHandoffStepError answers a store step of a move that failed: the move's refusal, a conflict, or unavailable state.
func writeHandoffStepError(w http.ResponseWriter, err error) {
	if refusal, ok := handoffRefusal(err); ok {
		writeAPIError(w, refusal)
		return
	}
	if errors.Is(err, state.ErrConflict) {
		writeError(w, 409, "conflict", notParkedSource)
		return
	}
	writeError(w, 503, "state_unavailable", "state unavailable")
}

// countingWriter counts the bytes written through it.
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
