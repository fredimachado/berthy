package statebackup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"berthy/internal/objectstore"
	"berthy/internal/scope"
	"berthy/internal/state"
)

// RestoreOptions names a snapshot in an S3-compatible bucket and the place to rebuild it. The credentials come from the caller,
// which reads them from the environment: they never come from a flag.
type RestoreOptions struct {
	Endpoint, Region, Bucket string
	// Object is the key of the snapshot, the .db object, and its sidecar is the .json beside it.
	Object string
	// Out is the directory to write into. It is created when missing, and must otherwise be empty.
	Out string
	// KeyFile is the saved key that opens the snapshot.
	KeyFile string
	// Project and Environment are the hosted environment the snapshot belongs to. They must match the object key, the sidecar, and the restored state's owner.
	Project, Environment string
	AccessKey, SecretKey string
}

// RestoreReport describes a restored state. It never holds a secret value: only the names of the secrets.
type RestoreReport struct {
	Path          string // Out/state.db
	Environment   string
	SchemaVersion int // the schema the restored state runs with
	Size          int64
	SHA256        string
	Secrets       []string // names only, sorted
}

// KeyMismatchError says the key file is not the key that opens the snapshot. It names both keys by ID, and never shows a key. It
// is an ErrWrongKey, which is what a restore reports for a key that does not open the state.
type KeyMismatchError struct {
	// Need is the ID of the key the snapshot's sidecar names, and Have the ID of the key file's key.
	Need, Have, File string
}

func (e *KeyMismatchError) Error() string {
	return "the snapshot needs key " + e.Need + "; " + e.File + " is key " + e.Have
}

func (e *KeyMismatchError) Is(target error) bool { return target == state.ErrWrongKey }

// ErrNoSnapshotFile is what a restore reports when the object is missing from the bucket.
var ErrNoSnapshotFile = Refusal("snapshot not found")

// Restore downloads a snapshot and its sidecar, checks the download against the sidecar, and opens the result with the key to
// prove the key decrypts it. It works without the agent and its server. A failure removes what the restore wrote, so a retry
// into the same directory is possible. The result is a state directory an agent can run with: set its state_dir to Out and
// use the same key.
func Restore(ctx context.Context, o RestoreOptions) (RestoreReport, error) {
	var rep RestoreReport
	if !strings.HasSuffix(o.Object, snapshotSuffix) {
		return rep, ErrNotSnapshot
	}
	keyProject, keyEnv, ok := scopeFromObjectKey(o.Object)
	if !ok || o.Project == "" || o.Environment == "" || keyProject != o.Project || keyEnv != o.Environment {
		return rep, ErrInvalidSidecar
	}
	store, err := objectstore.New(objectstore.Config{Endpoint: o.Endpoint, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey})
	if err != nil {
		return rep, err
	}
	sc, err := readRestoreSidecar(ctx, store, strings.TrimSuffix(o.Object, snapshotSuffix)+sidecarSuffix)
	if err != nil {
		return rep, err
	}
	if sc.Project != o.Project || sc.Environment != o.Environment {
		return rep, ErrInvalidSidecar
	}
	// The key is checked against the sidecar first, so a wrong key costs no download.
	have, err := state.KeyIDOfFile(o.KeyFile)
	if err != nil {
		return rep, err
	}
	if have != sc.KeyID {
		return rep, &KeyMismatchError{Need: sc.KeyID, Have: have, File: o.KeyFile}
	}
	created, err := prepareOutput(o.Out)
	if err != nil {
		return rep, err
	}
	fail := func(err error) (RestoreReport, error) {
		cleanupOutput(o.Out, created)
		return RestoreReport{}, err
	}
	rep.Path = filepath.Join(o.Out, "state.db")
	if err = download(ctx, store, o.Object, rep.Path, sc); err != nil {
		return fail(err)
	}
	st, err := state.Open(o.Out, o.KeyFile, o.Environment)
	if err != nil {
		return fail(err)
	}
	if err = st.CheckOwner(ctx, o.Project); err != nil {
		st.Close() //nolint:errcheck // The owner check failure determines the result.
		return fail(err)
	}
	rep.Environment, rep.Size, rep.SHA256 = o.Environment, sc.Size, sc.SHA256
	rep.SchemaVersion, rep.Secrets, err = describe(ctx, st)
	// The store closes before a failure removes its files, which Windows would refuse while it is open.
	rep, err = finishRestore(rep, err, st)
	if err != nil {
		return fail(err)
	}
	return rep, nil
}

func finishRestore(rep RestoreReport, err error, st io.Closer) (RestoreReport, error) {
	if closeErr := st.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return RestoreReport{}, err
	}
	return rep, err
}

// scopeFromObjectKey reads the hosted environment from a snapshot key <project>/<environment>/….
func scopeFromObjectKey(object string) (project, environment string, ok bool) {
	parts := strings.Split(object, "/")
	if len(parts) < 3 || !scope.ValidProject(parts[0]) || !scope.ValidEnvironment(parts[1]) {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// describe reads what a restored state holds: its schema version and the names of its secrets.
func describe(ctx context.Context, st *state.Store) (int, []string, error) {
	version, err := st.SchemaVersion(ctx)
	if err != nil {
		return 0, nil, err
	}
	secrets, err := st.Secrets(ctx)
	if err != nil {
		return 0, nil, err
	}
	var names []string
	for _, s := range secrets {
		names = append(names, s.Name)
	}
	return version, names, nil
}

// readRestoreSidecar reads the sidecar of a snapshot that is to be restored. A missing one is ErrNoSidecar.
func readRestoreSidecar(ctx context.Context, store objectstore.Store, key string) (Sidecar, error) {
	rc, _, err := store.Get(ctx, key)
	if errors.Is(err, objectstore.ErrNotFound) {
		return Sidecar{}, ErrNoSidecar
	}
	if err != nil {
		return Sidecar{}, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxSidecar+1))
	if err != nil {
		return Sidecar{}, err
	}
	var sc Sidecar
	if len(data) > maxSidecar || json.Unmarshal(data, &sc) != nil || sc.Format != SidecarFormat || !scope.ValidProject(sc.Project) || !scope.ValidEnvironment(sc.Environment) ||
		sc.Size < 0 || !sha256Hex.MatchString(sc.SHA256) || !keyIDHex.MatchString(sc.KeyID) {
		return Sidecar{}, ErrInvalidSidecar
	}
	return sc, nil
}

// prepareOutput makes the directory a restore writes into. It returns whether the directory was created, so a failed restore
// can remove it. A directory that already holds anything is ErrNotEmpty and is left alone.
func prepareOutput(dir string) (bool, error) {
	created := false
	entries, err := os.ReadDir(dir)
	switch {
	case os.IsNotExist(err):
		if err = os.MkdirAll(dir, 0700); err != nil {
			return false, err
		}
		created = true
	case err != nil:
		return false, err
	case len(entries) > 0:
		return false, ErrNotEmpty
	}
	return created, os.Chmod(dir, 0700)
}

// cleanupOutput removes what a failed restore wrote: the whole directory when it created it, and otherwise the state files.
func cleanupOutput(dir string, created bool) {
	if created {
		os.RemoveAll(dir) //nolint:errcheck // The restore failure determines the result; this removes its output.
		return
	}
	for _, name := range []string{"state.db", "state.db-wal", "state.db-shm", "state.db-journal", "owner.lock"} {
		os.Remove(filepath.Join(dir, name)) //nolint:errcheck // The restore failure determines the result; this removes its output.
	}
}

// download writes the object to path, which must not exist, and checks its size and SHA-256 against the sidecar.
func download(ctx context.Context, store objectstore.Store, key, path string, sc Sidecar) error {
	rc, _, err := store.Get(ctx, key)
	if errors.Is(err, objectstore.ErrNotFound) {
		return ErrNoSnapshotFile
	}
	if err != nil {
		return err
	}
	defer rc.Close()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), rc)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n != sc.Size || hex.EncodeToString(hash.Sum(nil)) != sc.SHA256 {
		return ErrChecksumMismatch
	}
	return nil
}
