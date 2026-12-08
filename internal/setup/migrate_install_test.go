package setup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kedgr/internal/state"
)

// LoadKeyStep loads the key a move installs only when it is the key of the moved state: its key id must be the one the
// source reported. A wrong key is never kept, and the error does not show the key (plan-39 C39-7).
func TestLoadKeyStepChecksKeyID(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, key, 0o600); err != nil {
		t.Fatal(err)
	}
	id, err := state.KeyIDOfBytes(key)
	if err != nil {
		t.Fatal(err)
	}
	other, err := state.KeyIDOfBytes(bytes.Repeat([]byte{8}, 32))
	if err != nil {
		t.Fatal(err)
	}
	step := LoadKeyStep()
	if step.Name != "key_file" {
		t.Fatalf("step name %q", step.Name)
	}
	for name, tc := range map[string]struct {
		file, keyID string
		ok          bool
	}{
		"the moved state's key": {path, id, true},
		"another key":           {path, other, false},
		"no key id":             {path, "", false},
		"no key file":           {"", id, false},
		"a missing file":        {filepath.Join(t.TempDir(), "absent"), id, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Session{Opts: Options{KeyFile: tc.file, StateKeyID: tc.keyID}}
			status, detail, err := step.Run(context.Background(), s)
			if tc.ok {
				if err != nil || status != StatusOK || !bytes.Equal(s.suppliedKey, key) {
					t.Fatalf("status %q %q %v, key loaded %t", status, detail, err, bytes.Equal(s.suppliedKey, key))
				}
				return
			}
			if err == nil || s.suppliedKey != nil {
				t.Fatalf("status %q %q %v, key kept %v, want a refusal and no key", status, detail, err, s.suppliedKey != nil)
			}
			if strings.Contains(err.Error(), string(key)) {
				t.Fatal("the error shows the key")
			}
		})
	}
}

// Run forgets the moved state when it ends, as it forgets the supplied key.
func TestRunClearsTheMovedState(t *testing.T) {
	moved := []byte("state bytes")
	s := &Session{Opts: Options{State: moved}}
	Run(context.Background(), s, nil, func(StepResult) {})
	if s.Opts.State != nil || !bytes.Equal(moved, make([]byte, len(moved))) {
		t.Fatalf("state %q after the run, buffer %q, want both cleared", s.Opts.State, moved)
	}
}
