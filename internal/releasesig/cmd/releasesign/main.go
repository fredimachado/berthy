// Command releasesign signs and checks the checksums.txt of a release in the release workflow. It is not part of the
// berthy binary.
//
//	releasesign sign <version> <checksums> <sig-out>
//	releasesign verify [--public-key-file <file>] <version> <checksums> <sig>
//	releasesign keygen
//
// sign reads an Ed25519 seed, written seed:<base64>, from RELEASE_SIGNING_KEY. verify checks with the keys embedded in
// internal/releasesig, or with the one key, written pub:<base64>, in --public-key-file. keygen prints a new seed and its
// public key, one labelled line each.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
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
		fmt.Fprintf(stdout, "%s\n%s\n", releasesig.EncodeSeed(priv.Seed()), releasesig.EncodePublicKey(pub))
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
	seed, err := releasesig.ParseSeed(value)
	switch {
	case errors.Is(err, releasesig.ErrPublicKeyNotSeed):
		return nil, errors.New("RELEASE_SIGNING_KEY holds a public key (pub:), not the seed (seed:)")
	case err != nil:
		return nil, errors.New("RELEASE_SIGNING_KEY is not seed:<base64 of a 32-byte Ed25519 seed>")
	}
	return seed, nil
}

func readPublic(path string) (ed25519.PublicKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("cannot read the public key file")
	}
	key, err := releasesig.ParsePublicKey(strings.TrimSuffix(string(b), "\n"))
	switch {
	case errors.Is(err, releasesig.ErrSeedNotPublicKey):
		return nil, errors.New("the public key file holds a seed (seed:), not a public key (pub:): discard that key pair")
	case err != nil:
		return nil, errors.New("the public key file does not hold one line pub:<base64 of a 32-byte Ed25519 public key>")
	}
	return key, nil
}
