package setup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// withKeyEnd is what setup sends on stdin to upload key: its bytes and the end marker.
func withKeyEnd(key []byte) []byte {
	return append(append([]byte(nil), key...), keyUploadEnd...)
}

// keyUploadRun runs keyUploadScript in sh, as root's shell runs it from the staged input, with a chown that does nothing, so
// the test needs neither root nor a kedgr user. It returns the result and the key's path.
func keyUploadRun(t *testing.T, oldKey, in []byte) (Result, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the upload script needs sh")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "chown"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	keyPath := filepath.Join(t.TempDir(), "keys", "lab.key")
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if oldKey != nil {
		if err := os.WriteFile(keyPath, oldKey, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	staged := filepath.Join(t.TempDir(), "in")
	if err := os.WriteFile(staged, in, 0o600); err != nil {
		t.Fatal(err)
	}
	// The root shell reads its input from the staged file, as stagedCommand arranges.
	res, err := runProcess(context.Background(), "sh", []string{"-c", "exec <\"$1\"\n" + keyUploadScript(filepath.ToSlash(keyPath)), "sh", staged}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res, keyPath
}

// The key crosses stdin with a completion marker after its 32 bytes, and the script puts it in place only when both
// arrived: a stream cut inside the key, or before the marker, leaves no short key, and a key already there stays (AGENTS.md:
// a credential sent over stdin ends with a completion marker).
func TestKeyUploadCommitsOnlyACompleteKey(t *testing.T) {
	key := bytes.Repeat([]byte{0x0a, 0x7f}, 16) // newlines inside the key are bytes like any other
	old := bytes.Repeat([]byte{0x01}, 32)
	complete := withKeyEnd(key)
	t.Run("complete", func(t *testing.T) {
		res, keyPath := keyUploadRun(t, nil, complete)
		got, err := os.ReadFile(keyPath)
		if res.Code != 0 || err != nil || !bytes.Equal(got, key) {
			t.Fatalf("upload = %d %q, key %v %v, want the key in place", res.Code, res.Stderr, got, err)
		}
		if bytes.Contains(res.Stdout, key) || bytes.Contains(res.Stderr, key) {
			t.Fatal("the script printed the key")
		}
	})
	for name, in := range map[string][]byte{
		"cut inside the key":     key[:20],
		"cut before the marker":  key,
		"cut inside the marker":  complete[:len(complete)-4],
		"a different end marker": append(append([]byte(nil), key...), "done\n"...),
		// The same length as the marker, but a NUL in place of its final LF: command substitution would drop it (S6-F6).
		"a NUL for the final LF":   append(append([]byte(nil), key...), strings.TrimSuffix(keyUploadEnd, "\n")+"\x00"...),
		"a NUL for the first byte": append(append([]byte(nil), key...), "\x00"+keyUploadEnd[1:]...),
	} {
		for _, oldKey := range [][]byte{nil, old} {
			t.Run(name, func(t *testing.T) {
				res, keyPath := keyUploadRun(t, oldKey, in)
				if res.Code == 0 {
					t.Fatalf("upload of %d bytes succeeded, want it refused", len(in))
				}
				got, err := os.ReadFile(keyPath)
				switch {
				case oldKey == nil && !os.IsNotExist(err):
					t.Fatalf("key %v %v, want none in place", got, err)
				case oldKey != nil && !bytes.Equal(got, oldKey):
					t.Fatalf("key %v %v, want the old key kept", got, err)
				}
				left, _ := filepath.Glob(filepath.Join(filepath.Dir(keyPath), ".key.*"))
				if len(left) != 0 {
					t.Fatalf("temporary files left: %v", left)
				}
				if bytes.Contains(res.Stderr, key[:20]) {
					t.Fatal("the refusal printed the key")
				}
			})
		}
	}
}
