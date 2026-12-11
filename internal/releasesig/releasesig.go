// Package releasesig signs and verifies the checksums.txt of a Kedgr release. The release workflow signs, with the
// Ed25519 key it holds, the line "kedgr release <version>" followed by the exact bytes of checksums.txt, and publishes the
// signature as checksums.txt.sig: one line of standard base64. A CLI trusts a release only when one of Keys verifies it for
// the version it asked for, so a signature cannot be moved to another release.
package releasesig

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	ErrNoKeys      = errors.New("no release signing key")
	ErrMalformed   = errors.New("not a release signature")
	ErrSignature   = errors.New("the signature does not match")
	ErrNoEntry     = errors.New("no checksum entry for the file")
	ErrManyEntries = errors.New("more than one checksum entry for the file")
)

// Keys are the public keys of Kedgr's release signing keys. The repository owner adds each one, as the pub:<base64> line
// keygen prints, as a string argument of parseKeys when the release workflow gets its RELEASE_SIGNING_KEY (CONTRIBUTING.md).
// While it is empty, no download can be verified. A value that is not a labelled public key panics when the package loads.
var Keys = mustKeys(parseKeys(
	"pub:kVR75en20QsQYfcqiD7T2dHHEjz854AhSebF2eXWej8=",
))

// A seed and a public key are both 32 bytes of base64, so each is written with its own label: pasting one where the other
// belongs fails where it enters instead of putting a seed into the repository.
const (
	seedLabel   = "seed:"
	publicLabel = "pub:"
)

var (
	ErrSeedShape        = errors.New("not seed:<base64 of a 32-byte Ed25519 seed>")
	ErrPublicKeyShape   = errors.New("not pub:<base64 of a 32-byte Ed25519 public key>")
	ErrSeedNotPublicKey = errors.New("a seed (seed:), not a public key (pub:)")
	ErrPublicKeyNotSeed = errors.New("a public key (pub:), not a seed (seed:)")
)

// decode reads label followed by the base64 of size bytes. A value with the other label is refused as swapped. No error
// repeats the value.
func decode(s, label, other string, size int, shape, swapped error) ([]byte, error) {
	rest, ok := strings.CutPrefix(s, label)
	if !ok {
		if strings.HasPrefix(s, other) {
			return nil, swapped
		}
		return nil, shape
	}
	b, err := base64.StdEncoding.DecodeString(rest)
	if strings.ContainsAny(rest, "\r\n") || err != nil || len(b) != size { // the base64 decoder skips line breaks
		return nil, shape
	}
	return b, nil
}

// ParseSeed reads a signing seed written as seed:<base64>.
func ParseSeed(s string) ([]byte, error) {
	return decode(s, seedLabel, publicLabel, ed25519.SeedSize, ErrSeedShape, ErrPublicKeyNotSeed)
}

// ParsePublicKey reads a public key written as pub:<base64>.
func ParsePublicKey(s string) (ed25519.PublicKey, error) {
	b, err := decode(s, publicLabel, seedLabel, ed25519.PublicKeySize, ErrPublicKeyShape, ErrSeedNotPublicKey)
	if err != nil {
		return nil, err
	}
	return ed25519.PublicKey(b), nil
}

func EncodeSeed(seed []byte) string { return seedLabel + base64.StdEncoding.EncodeToString(seed) }

func EncodePublicKey(pub ed25519.PublicKey) string {
	return publicLabel + base64.StdEncoding.EncodeToString(pub)
}

func parseKeys(encoded ...string) ([]ed25519.PublicKey, error) {
	keys := make([]ed25519.PublicKey, 0, len(encoded))
	for i, e := range encoded {
		k, err := ParsePublicKey(e)
		if err != nil {
			return nil, fmt.Errorf("embedded key %d is %w", i+1, err)
		}
		keys = append(keys, k)
	}
	return keys, nil
}

func mustKeys(keys []ed25519.PublicKey, err error) []ed25519.PublicKey {
	if err != nil {
		panic("releasesig: " + err.Error())
	}
	return keys
}

// message is what a release signature covers: the version binds the signature to one release.
func message(version string, checksums []byte) []byte {
	return append([]byte("kedgr release "+version+"\n"), checksums...)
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

var sumLine = regexp.MustCompile(`^([0-9a-f]{64}) [ *](.+)$`)

// Digest verifies that sig signs checksums for version with one of pubs, and returns the SHA-256 (64 lowercase hex
// digits) that checksums names for asset. It returns ErrNoKeys, ErrMalformed or ErrSignature from Verify, ErrNoEntry
// when no line names asset, and ErrManyEntries when more than one does.
func Digest(pubs []ed25519.PublicKey, version string, checksums, sig []byte, asset string) (string, error) {
	if err := Verify(pubs, version, checksums, sig); err != nil {
		return "", err
	}
	var digests []string
	for _, line := range strings.Split(string(checksums), "\n") {
		if m := sumLine.FindStringSubmatch(line); m != nil && m[2] == asset {
			digests = append(digests, m[1])
		}
	}
	switch len(digests) {
	case 0:
		return "", ErrNoEntry
	case 1:
		return digests[0], nil
	default:
		return "", ErrManyEntries
	}
}
