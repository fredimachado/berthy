package setup

import (
	"context"
	"errors"

	"kedgr/internal/state"
)

// errMovedKey refuses a key file that is not the key of the moved state. It names neither key.
var errMovedKey = errors.New("the key file is not the key of the moved state")

// LoadKeyStep reads Opts.KeyFile into the session and requires its key id to be Opts.StateKeyID, the id of the key that
// seals the moved state. It is the first step of a move's install run, because Run forgets the key the check step loaded
// when the run that holds it ends (plan-39 C39-7).
func LoadKeyStep() Step {
	return Step{"key_file", loadKeyStep}
}

func loadKeyStep(_ context.Context, s *Session) (string, string, error) {
	clear(s.suppliedKey)
	s.suppliedKey, s.suppliedKeyErr = nil, nil
	if s.Opts.KeyFile == "" || s.Opts.StateKeyID == "" {
		return "", "", errMovedKey
	}
	key, err := readKeyFile(s.Opts.KeyFile)
	if err != nil {
		return "", "", err
	}
	if id, err := state.KeyIDOfBytes(key); err != nil || id != s.Opts.StateKeyID {
		clear(key)
		return "", "", errMovedKey
	}
	s.suppliedKey = key
	return StatusOK, "the key of the moved state", nil
}
