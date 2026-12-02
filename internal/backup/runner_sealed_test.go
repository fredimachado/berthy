package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"

	"berthy/internal/backupcrypt"
	"berthy/internal/manifest"
	"berthy/internal/objectstore"
)

func encrypt(g *rig, name string) {
	b := g.m.Backups[name]
	b.Encrypt = true
	g.m.Backups[name] = b
}

func currentKey(t *testing.T, g *rig) backupcrypt.Key {
	t.Helper()
	id, secret, err := g.st.CurrentBackupKey()
	if err != nil {
		t.Fatal(err)
	}
	return backupcrypt.Key{ID: id, Secret: secret}
}

func open(t *testing.T, stored []byte, k backupcrypt.Key, b backupcrypt.Binding) []byte {
	t.Helper()
	plain, err := io.ReadAll(backupcrypt.NewReader(bytes.NewReader(stored), k, b))
	if err != nil {
		t.Fatalf("decrypting the stored object: %v", err)
	}
	return plain
}

func TestAnEncryptedVolumeBackupStoresCiphertextNamedByTheStateKey(t *testing.T) {
	g := newRig(t)
	encrypt(g, "uploads")
	g.archive("the-archive-bytes")
	res := g.run("uploads")
	wantKey := "demo/prod/files/uploads/uploads/20261116T100100Z-1.tar.gz.enc"
	if res.Key != wantKey || res.Run.Status != "succeeded" {
		t.Fatalf("result: %+v", res)
	}
	if got := g.objs.keys(); !slices.Equal(got, []string{"demo/prod/files/uploads/uploads/20261116T100100Z-1.json", wantKey}) {
		t.Fatalf("objects: %v", got)
	}
	stored := g.objs.objects[wantKey]
	if !bytes.HasPrefix(stored, []byte(backupcrypt.Magic)) || bytes.Contains(stored, []byte("the-archive-bytes")) {
		t.Fatalf("the stored object is not sealed: %q", stored)
	}
	sc := g.sidecarOf(wantKey)
	if sc.Format != EncryptedSidecarFormat || sc.KeyID != g.st.KeyID() || sc.Size != int64(len(stored)) || sc.SHA256 != sum(string(stored)) {
		t.Fatalf("sidecar %+v; stored %d bytes, state key %s", sc, len(stored), g.st.KeyID())
	}
	k := currentKey(t, g)
	if got := open(t, stored, k, backupcrypt.Binding{Project: "demo", Environment: "prod", Backup: "uploads", ObjectKey: wantKey}); string(got) != "the-archive-bytes" {
		t.Fatalf("decrypted %q", got)
	}
	if rec := g.lastRun("uploads"); rec.ObjectKey != wantKey || rec.SHA256 != sc.SHA256 || rec.Size != sc.Size {
		t.Fatalf("recorded run: %+v", rec)
	}
	list, err := g.runner.List(context.Background(), g.m, "uploads")
	if err != nil || len(list) != 1 || list[0].Key != wantKey || list[0].KeyID != k.ID || list[0].Format != EncryptedSidecarFormat {
		t.Fatalf("list: %+v %v", list, err)
	}
}

func TestAnEncryptedCommandBackupStoresItsGzipSealed(t *testing.T) {
	g, _ := commandRig(t)
	encrypt(g, "main-db")
	res := g.run("main-db")
	wantKey := "demo/prod/db/command/main-db/20261116T100100Z-1.gz.enc"
	if res.Key != wantKey || res.Run.Status != "succeeded" {
		t.Fatalf("result: %+v", res)
	}
	stored := g.objs.objects[wantKey]
	sc := g.sidecarOf(wantKey)
	if sc.Format != EncryptedCommandSidecarFormat || sc.KeyID != g.st.KeyID() || sc.Size != int64(len(stored)) || sc.SHA256 != sum(string(stored)) {
		t.Fatalf("sidecar %+v", sc)
	}
	plain := open(t, stored, currentKey(t, g), backupcrypt.Binding{Project: "demo", Environment: "prod", Backup: "main-db", ObjectKey: wantKey})
	if got := gunzip(t, plain); got != "PGDMP-part-one part-two" {
		t.Fatalf("stored output %q", got)
	}
}

// recordingStore keeps what an upload of an object read before its source failed, and stores nothing of a failed upload.
type recordingStore struct {
	*memStore
	mu      sync.Mutex
	partial []byte
	err     error
}

func (s *recordingStore) Put(ctx context.Context, key string, r io.Reader, meta map[string]string) (int64, error) {
	if strings.HasSuffix(key, sidecarSuffix) {
		return s.memStore.Put(ctx, key, r, meta)
	}
	b, err := io.ReadAll(r)
	s.mu.Lock()
	s.partial, s.err = b, err
	s.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return s.memStore.Put(ctx, key, bytes.NewReader(b), meta)
}

func TestAnEncryptedBackupOfAFailingCommandLeavesNothing(t *testing.T) {
	g, cmds := commandRig(t)
	encrypt(g, "main-db")
	rs := &recordingStore{memStore: g.objs}
	g.runner.Objects = func(context.Context, manifest.Destination) (objectstore.Store, error) { return rs, nil }
	out := make([]byte, 3*backupcrypt.ChunkSize)
	if _, err := rand.Read(out); err != nil {
		t.Fatal(err)
	}
	cmds.out, cmds.outcome = [][]byte{out}, exited(3)
	res := g.run("main-db")
	if res.Run.Status != "failed" || !strings.Contains(res.Run.Detail, "exited with code 3") {
		t.Fatalf("run: %+v", res.Run)
	}
	if keys := g.objs.keys(); len(keys) != 0 {
		t.Fatalf("objects left: %v", keys)
	}
	rs.mu.Lock()
	partial, uploadErr := rs.partial, rs.err
	rs.mu.Unlock()
	if uploadErr == nil || len(partial) <= backupcrypt.HeaderLen || !bytes.HasPrefix(partial, []byte(backupcrypt.Magic)) {
		t.Fatalf("upload error %v; %d bytes read, sealed %t", uploadErr, len(partial), bytes.HasPrefix(partial, []byte(backupcrypt.Magic)))
	}
	// What reached storage before the failure is not a complete sealed stream: it has no last chunk.
	_, err := io.ReadAll(backupcrypt.NewReader(bytes.NewReader(partial), currentKey(t, g), g.runner.binding("main-db", res.Key)))
	if !errors.Is(err, backupcrypt.ErrInvalid) {
		t.Fatalf("reading what was uploaded: %v, want ErrInvalid", err)
	}
}

func TestReadSidecarRefusesASealedFormatWithoutAKeyID(t *testing.T) {
	g := newRig(t)
	encrypt(g, "uploads")
	g.archive("sealed")
	sealed := g.run("uploads")
	plain := g.m.Backups["uploads"]
	plain.Encrypt = false
	g.m.Backups["uploads"] = plain
	g.archive("plain")
	plainRun := g.run("uploads")
	ctx := context.Background()
	if _, f, err := g.runner.readSidecar(ctx, g.objs, sidecarKeyOf(sealed.Key)); err != nil || !f.sealed {
		t.Fatalf("a valid sealed sidecar: %+v %v", f, err)
	}
	for _, tc := range []struct {
		name, key, keyID string
	}{
		{"sealed without a key ID", sealed.Key, ""},
		{"sealed with an uppercase key ID", sealed.Key, strings.ToUpper(g.st.KeyID())},
		{"sealed with a short key ID", sealed.Key, g.st.KeyID()[:15]},
		{"plaintext with a key ID", plainRun.Key, g.st.KeyID()},
	} {
		sc := g.sidecarOf(tc.key)
		sc.KeyID = tc.keyID
		body, err := json.Marshal(sc)
		if err != nil {
			t.Fatal(err)
		}
		g.objs.put(sidecarKeyOf(tc.key), body)
		if _, _, err := g.runner.readSidecar(ctx, g.objs, sidecarKeyOf(tc.key)); !errors.Is(err, ErrInvalidSidecar) {
			t.Errorf("%s: %v, want ErrInvalidSidecar", tc.name, err)
		}
	}
}
