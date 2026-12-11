// Command releasesign signs and checks the checksums.txt of a release in the release workflow. It is not part of the
// kedgr binary.
//
//	releasesign sign <version> <checksums> <sig-out>
//	releasesign verify [--public-key-file <file>] <version> <checksums> <sig>
//	releasesign keygen
//	releasesign embedded-keys
//
// sign reads an Ed25519 seed, written seed:<base64>, from RELEASE_SIGNING_KEY. verify checks with the keys embedded in
// internal/releasesig, or with the one key, written pub:<base64>, in --public-key-file. keygen prints a new seed and its
// public key, one labelled line each. embedded-keys reads Go source from stdin and prints its release public keys.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"strconv"
	"strings"

	"kedgr/internal/releasesig"
)

const usage = "usage: releasesign sign <version> <checksums> <sig-out>\n" +
	"       releasesign verify [--public-key-file <file>] <version> <checksums> <sig>\n" +
	"       releasesign keygen\n" +
	"       releasesign embedded-keys\n"

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Getenv, os.Stdout, os.Stderr)) }

func run(args []string, stdin io.Reader, getenv func(string) string, stdout, stderr io.Writer) int {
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
	case mode == "embedded-keys" && len(args) == 0:
		const invalid = "cannot read embedded release public keys"
		file, err := parser.ParseFile(token.NewFileSet(), "releasesig.go", stdin, parser.SkipObjectResolution)
		if err != nil {
			return fail(invalid)
		}
		var declaration *ast.ValueSpec
		for _, decl := range file.Decls {
			variables, ok := decl.(*ast.GenDecl)
			if !ok || variables.Tok != token.VAR {
				continue
			}
			for _, spec := range variables.Specs {
				value := spec.(*ast.ValueSpec)
				for _, name := range value.Names {
					if name.Name != "Keys" {
						continue
					}
					if declaration != nil || len(value.Names) != 1 || len(value.Values) != 1 {
						return fail(invalid)
					}
					declaration = value
				}
			}
		}
		if declaration == nil {
			return fail(invalid)
		}
		outer, ok := declaration.Values[0].(*ast.CallExpr)
		if !ok || len(outer.Args) != 1 || outer.Ellipsis.IsValid() {
			return fail(invalid)
		}
		name, ok := outer.Fun.(*ast.Ident)
		if !ok || name.Name != "mustKeys" {
			return fail(invalid)
		}
		inner, ok := outer.Args[0].(*ast.CallExpr)
		if !ok || len(inner.Args) == 0 || inner.Ellipsis.IsValid() {
			return fail(invalid)
		}
		name, ok = inner.Fun.(*ast.Ident)
		if !ok || name.Name != "parseKeys" {
			return fail(invalid)
		}
		encoded := make([]string, 0, len(inner.Args))
		for _, argument := range inner.Args {
			literal, ok := argument.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return fail(invalid)
			}
			text, err := strconv.Unquote(literal.Value)
			if err != nil {
				return fail(invalid)
			}
			key, err := releasesig.ParsePublicKey(text)
			if err != nil {
				return fail(invalid)
			}
			encoded = append(encoded, releasesig.EncodePublicKey(key))
		}
		fmt.Fprintln(stdout, strings.Join(encoded, "\n"))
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
