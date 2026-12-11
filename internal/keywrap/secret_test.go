package keywrap

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"testing"
)

func TestWrapSecretIsNotAKeyAnswer(t *testing.T) {
	p, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{1, 32, 256} {
		secret := bytes.Repeat([]byte{42}, size)
		answer, err := WrapSecret(p.PublicLine(), secret)
		if err != nil {
			t.Fatal(err)
		}
		for _, ending := range []uint8{endBare, endLF, endCRLF} {
			got, err := p.UnwrapSecret(withEnding(answer, ending))
			if err != nil || !bytes.Equal(got, secret) {
				t.Fatal("secret round trip failed", err)
			}
		}
		if got, err := p.Unwrap(answer); !errors.Is(err, ErrAnswer) || got != nil {
			t.Fatal("key unwrap accepted a secret answer")
		}
	}
	answer, err := Wrap(p.PublicLine(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := p.UnwrapSecret(answer); !errors.Is(err, ErrAnswer) || got != nil {
		t.Fatal("secret unwrap accepted a key answer")
	}
	for _, size := range []int{0, 257} {
		if _, err := WrapSecret(p.PublicLine(), make([]byte, size)); err == nil {
			t.Fatal("accepted invalid secret length")
		}
		cipher, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, &p.key.PublicKey, make([]byte, size), []byte("kedgr secret wrap v1"))
		if err != nil {
			t.Fatal(err)
		}
		wire := []byte("kedgr-secret-wrap/1 ok " + base64.StdEncoding.EncodeToString(cipher))
		if got, err := p.UnwrapSecret(wire); !errors.Is(err, ErrAnswer) || got != nil {
			t.Fatal("unwrapped invalid secret length")
		}
	}
}

// unwrapFailureLayer exposes the parser stage only to tests, without a mutable production hook.
func (p *Private) unwrapFailureLayer(answer []byte, secret bool) string {
	prefix, oaepLabel, minSize, maxSize := answerPrefix, label, 32, 32
	if secret {
		prefix, oaepLabel, minSize, maxSize = secretAnswerPrefix, secretLabel, 1, 256
	}
	_, layer, _ := p.unwrap(answer, prefix, oaepLabel, minSize, maxSize)
	return layer
}

func TestSecretWrapIsDomainSeparated(t *testing.T) {
	p, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	secret, err := WrapSecret(p.PublicLine(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	key, err := Wrap(p.PublicLine(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		wire   []byte
		secret bool
		unwrap func([]byte) ([]byte, error)
	}{
		{bytes.Replace(secret, []byte("kedgr-secret-wrap/1 ok "), []byte("kedgr-key-wrap/1 ok "), 1), false, p.Unwrap},
		{bytes.Replace(key, []byte("kedgr-key-wrap/1 ok "), []byte("kedgr-secret-wrap/1 ok "), 1), true, p.UnwrapSecret},
	} {
		if got, err := tc.unwrap(tc.wire); !errors.Is(err, ErrAnswer) || got != nil {
			t.Fatal("accepted an answer from the other domain")
		}
		if layer := p.unwrapFailureLayer(tc.wire, tc.secret); layer != "oaep" {
			t.Fatalf("refused at %q, want OAEP label check", layer)
		}
	}
}
