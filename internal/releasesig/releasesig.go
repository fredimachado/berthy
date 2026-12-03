// Package releasesig signs and verifies the checksums.txt of a Berthy release. The release workflow signs, with the
// Ed25519 key it holds, the line "berthy release <version>" followed by the exact bytes of checksums.txt, and publishes the
// signature as checksums.txt.sig: one line of standard base64. A CLI trusts a release only when one of Keys verifies it for
// the version it asked for, so a signature cannot be moved to another release.
package releasesig

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
)

var (
	ErrNoKeys    = errors.New("no release signing key")
	ErrMalformed = errors.New("not a release signature")
	ErrSignature = errors.New("the signature does not match")
)

// Keys are the public keys of Berthy's release signing keys. The repository owner adds each one as a base64 string argument
// of parseKeys when the release workflow gets its RELEASE_SIGNING_KEY (CONTRIBUTING.md). While it is empty, no download can
// be verified.
var Keys = parseKeys()

func parseKeys(encoded ...string) []ed25519.PublicKey {
	keys := make([]ed25519.PublicKey, 0, len(encoded))
	for _, e := range encoded {
		k, err := base64.StdEncoding.DecodeString(e)
		if err != nil || len(k) != ed25519.PublicKeySize {
			panic("releasesig: an embedded key is not a base64 Ed25519 public key")
		}
		keys = append(keys, ed25519.PublicKey(k))
	}
	return keys
}

// message is what a release signature covers: the version binds the signature to one release.
func message(version string, checksums []byte) []byte {
	return append([]byte("berthy release "+version+"\n"), checksums...)
}

// Sign returns the checksums.txt.sig of a release. seed is an Ed25519 seed of ed25519.SeedSize bytes; Sign panics on any
// other length, so a caller checks a seed it read.
func Sign(seed []byte, version string, checksums []byte) []byte {
	sig := ed25519.Sign(ed25519.NewKeyFromSeed(seed), message(version, checksums))
	return append([]byte(base64.StdEncoding.EncodeToString(sig)), '\n')
}

// Verify checks that sig, the content of checksums.txt.sig, signs checksums for version with one of pubs.
func Verify(pubs []ed25519.PublicKey, version string, checksums, sig []byte) error {
	if len(pubs) == 0 {
		return ErrNoKeys
	}
	line := bytes.TrimSuffix(sig, []byte("\n"))
	if bytes.ContainsAny(line, "\r\n") { // the base64 decoder skips line breaks
		return ErrMalformed
	}
	raw, err := base64.StdEncoding.DecodeString(string(line))
	if err != nil || len(raw) != ed25519.SignatureSize {
		return ErrMalformed
	}
	msg := message(version, checksums)
	for _, pub := range pubs {
		if len(pub) == ed25519.PublicKeySize && ed25519.Verify(pub, msg, raw) {
			return nil
		}
	}
	return ErrSignature
}
