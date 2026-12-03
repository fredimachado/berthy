package releasesig

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"testing"
)

var testSums = []byte("1111111111111111111111111111111111111111111111111111111111111111  berthy-linux-amd64\n")

func testKey(t *testing.T, b byte) ([]byte, ed25519.PublicKey) {
	t.Helper()
	seed := bytes.Repeat([]byte{b}, ed25519.SeedSize)
	return seed, ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
}

func TestSignedChecksumsVerify(t *testing.T) {
	seed, pub := testKey(t, 1)
	_, other := testKey(t, 2)
	sig := Sign(seed, "v1.0.0", testSums)
	if err := Verify([]ed25519.PublicKey{other, pub}, "v1.0.0", testSums, sig); err != nil {
		t.Fatalf("Verify = %v", err)
	}
	if bytes.Count(sig, []byte("\n")) != 1 || sig[len(sig)-1] != '\n' {
		t.Fatalf("signature file is not one line: %q", sig)
	}
}

func TestVerifyRefusals(t *testing.T) {
	seed, pub := testKey(t, 1)
	_, other := testKey(t, 2)
	keys := []ed25519.PublicKey{pub}
	sig := Sign(seed, "v1.0.0", testSums)
	flipped := bytes.Clone(testSums)
	flipped[3] ^= 1
	for _, tc := range []struct {
		name      string
		keys      []ed25519.PublicKey
		version   string
		checksums []byte
		sig       []byte
		want      error
	}{
		{"another version", keys, "v1.0.1", testSums, sig, ErrSignature},
		{"one changed byte", keys, "v1.0.0", flipped, sig, ErrSignature},
		{"another key", []ed25519.PublicKey{other}, "v1.0.0", testSums, sig, ErrSignature},
		{"no keys", nil, "v1.0.0", testSums, sig, ErrNoKeys},
		{"empty keys", []ed25519.PublicKey{}, "v1.0.0", testSums, sig, ErrNoKeys},
		{"not base64", keys, "v1.0.0", testSums, []byte("not base64!\n"), ErrMalformed},
		{"short", keys, "v1.0.0", testSums, sig[:20], ErrMalformed},
		{"empty", keys, "v1.0.0", testSums, nil, ErrMalformed},
		{"two lines", keys, "v1.0.0", testSums, append(bytes.Clone(sig), sig...), ErrMalformed},
		{"CRLF", keys, "v1.0.0", testSums, append(bytes.Clone(sig[:len(sig)-1]), '\r', '\n'), ErrMalformed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := Verify(tc.keys, tc.version, tc.checksums, tc.sig); !errors.Is(err, tc.want) {
				t.Fatalf("Verify = %v, want %v", err, tc.want)
			}
		})
	}
	t.Run("no trailing newline", func(t *testing.T) {
		if err := Verify(keys, "v1.0.0", testSums, bytes.TrimSuffix(sig, []byte("\n"))); err != nil {
			t.Fatalf("Verify = %v", err)
		}
	})
}

func TestEmbeddedKeysAreEd25519PublicKeys(t *testing.T) {
	for i, k := range Keys {
		if len(k) != ed25519.PublicKeySize {
			t.Errorf("key %d has %d bytes", i, len(k))
		}
	}
}
