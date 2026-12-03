// Command releasesign signs and checks the checksums.txt of a release in the release workflow. It is not part of the
// berthy binary.
//
//	releasesign sign <version> <checksums> <sig-out>
//	releasesign verify [--public-key-file <file>] <version> <checksums> <sig>
//	releasesign keygen
//
// sign reads a base64 Ed25519 seed from RELEASE_SIGNING_KEY. verify checks with the keys embedded in internal/releasesig, or
// with the one key in --public-key-file. keygen prints a new seed and its public key, one base64 line each, for a dry run
// that must not use the release key.
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"berthy/internal/releasesig"
)

const usage = "usage: releasesign sign <version> <checksums> <sig-out>\n" +
	"       releasesign verify [--public-key-file <file>] <version> <checksums> <sig>\n" +
	"       releasesign keygen\n"

func main() { os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr)) }

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fail := func(msg string) int { fmt.Fprintln(stderr, msg); return 1 }
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	mode, args := args[0], args[1:]
	switch {
	case mode == "sign" && len(args) == 3:
		seed, err := readSeed(getenv("RELEASE_SIGNING_KEY"))
		if err != nil {
			return fail(err.Error())
		}
		sums, err := os.ReadFile(args[1])
		if err != nil {
			return fail("cannot read the checksums file")
		}
		if err := os.WriteFile(args[2], releasesig.Sign(seed, args[0], sums), 0o644); err != nil {
			return fail("cannot write the signature file")
		}
		return 0
	case mode == "verify" && (len(args) == 3 || len(args) == 5 && args[0] == "--public-key-file"):
		keys := releasesig.Keys
		if len(args) == 5 {
			key, err := readPublic(args[1])
			if err != nil {
				return fail(err.Error())
			}
			keys, args = []ed25519.PublicKey{key}, args[2:]
		}
		sums, err := os.ReadFile(args[1])
		if err != nil {
			return fail("cannot read the checksums file")
		}
		sig, err := os.ReadFile(args[2])
		if err != nil {
			return fail("cannot read the signature file")
		}
		switch err := releasesig.Verify(keys, args[0], sums, sig); {
		case errors.Is(err, releasesig.ErrNoKeys):
			return fail("internal/releasesig embeds no release signing key")
		case errors.Is(err, releasesig.ErrMalformed):
			return fail("checksums.txt.sig is not a release signature")
		case err != nil:
			return fail("checksums.txt.sig does not sign this checksums.txt for " + args[0] + " with the release key")
		}
		fmt.Fprintf(stdout, "checksums.txt.sig verifies for %s\n", args[0])
		return 0
	case mode == "keygen" && len(args) == 0:
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return fail("cannot generate a key")
		}
		enc := base64.StdEncoding.EncodeToString
		fmt.Fprintf(stdout, "%s\n%s\n", enc(priv.Seed()), enc(pub))
		return 0
	}
	fmt.Fprint(stderr, usage)
	return 2
}

// readSeed decodes the signing secret. Its errors never repeat the value.
func readSeed(value string) ([]byte, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, errors.New("RELEASE_SIGNING_KEY is not set")
	}
	seed, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("RELEASE_SIGNING_KEY is not a base64 Ed25519 seed of 32 bytes")
	}
	return seed, nil
}

func readPublic(path string) (ed25519.PublicKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("cannot read the public key file")
	}
	line := bytes.TrimSuffix(b, []byte("\n"))
	key, err := base64.StdEncoding.DecodeString(string(line))
	if bytes.ContainsAny(line, "\r\n") || err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("the public key file does not hold one base64 Ed25519 public key")
	}
	return key, nil
}
