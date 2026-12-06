package state

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"testing"
)

func TestTheBackupKeyIsDerivedFromTheStateKeyAndNamedByItsID(t *testing.T) {
	raw := randomKey(t)
	s, dir, keyFile := keyedStore(t, raw)
	id, secret, err := s.CurrentBackupKey()
	if err != nil {
		t.Fatal(err)
	}
	if id != s.KeyID() {
		t.Fatalf("backup key ID %s, want the state key ID %s", id, s.KeyID())
	}
	if bytes.Equal(secret[:], raw) || secret == ([32]byte{}) {
		t.Fatal("the backup key is the raw state key or empty")
	}
	if got, err := s.BackupKey(t.Context(), id); err != nil || got != secret {
		t.Fatalf("BackupKey(%s): error %v, want the current backup key", id, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir, keyFile, "prod")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if againID, again, err := reopened.CurrentBackupKey(); err != nil || againID != id || again != secret {
		t.Fatalf("after a reopen: ID %s, error %v, same secret %t", againID, err, again == secret)
	}
	other, _, _ := keyedStore(t, randomKey(t))
	if _, otherSecret, err := other.CurrentBackupKey(); err != nil || otherSecret == secret {
		t.Fatalf("another state key: error %v, same backup key %t", err, otherSecret == secret)
	}
}

func TestARetiredBackupKeyOutlivesThePreviousKey(t *testing.T) {
	s, _, _ := keyedStore(t, randomKey(t))
	ctx := context.Background()
	oldID, oldSecret, err := s.CurrentBackupKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RotateKey(ctx, rotator, false); err != nil {
		t.Fatal(err)
	}
	if err := s.ForgetPreviousKey(ctx, s.KeyID()); err != nil {
		t.Fatal(err)
	}
	if s.HasPreviousKey() {
		t.Fatal("the previous state key is still held")
	}
	if got, err := s.BackupKey(ctx, oldID); err != nil || got != oldSecret {
		t.Fatalf("BackupKey(%s) after the rotation: error %v, want the retired backup key", oldID, err)
	}
	newID, newSecret, err := s.CurrentBackupKey()
	if err != nil || newID == oldID || newSecret == oldSecret {
		t.Fatalf("after the rotation: ID %s (was %s), error %v, same secret %t", newID, oldID, err, newSecret == oldSecret)
	}
	if _, err := s.BackupKey(ctx, "0000000000000000"); !errors.Is(err, ErrNoBackupKey) {
		t.Fatalf("BackupKey of an unknown ID: %v, want ErrNoBackupKey", err)
	}
}

func TestRetiredBackupKeysSurviveASecondRotationAndAReopen(t *testing.T) {
	s, dir, keyFile := keyedStore(t, randomKey(t))
	ctx := context.Background()
	retired := map[string][32]byte{}
	for range 2 {
		id, secret, err := s.CurrentBackupKey()
		if err != nil {
			t.Fatal(err)
		}
		retired[id] = secret
		if _, err := s.RotateKey(ctx, rotator, false); err != nil {
			t.Fatal(err)
		}
		if err := s.ForgetPreviousKey(ctx, s.KeyID()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir, keyFile, "prod")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for id, secret := range retired {
		if got, err := reopened.BackupKey(ctx, id); err != nil || got != secret {
			t.Fatalf("BackupKey(%s) after two rotations and a reopen: error %v, want the retired backup key", id, err)
		}
	}
}

func TestBackupKeyDerivationIsFrozen(t *testing.T) {
	// Confirmed with deriveBackupKey and key bytes 0 through 31 at f31d9cfb on 2026-12-06.
	const want = "9fb189ffc3e001ce6c620472d1b73ed16cac519330c9971abbdef9387036d36d"
	got, err := deriveBackupKey(formatPinKey())
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(got[:]) != want {
		t.Fatalf("derived backup key = %x, want %s", got, want)
	}
}
