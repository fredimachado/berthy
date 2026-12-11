package releasesig

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

var testSums = []byte("1111111111111111111111111111111111111111111111111111111111111111  kedgr-linux-amd64\n")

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

// A seed and a public key are both 32 bytes, so only their labels keep one from being pasted where the other belongs.
func TestParseKeysTakesOnlyLabelledPublicKeys(t *testing.T) {
	seed, pub := testKey(t, 1)
	_, other := testKey(t, 2)
	b64 := base64.StdEncoding.EncodeToString
	keys, err := parseKeys("pub:"+b64(pub), "pub:"+b64(other))
	if err != nil || len(keys) != 2 || !bytes.Equal(keys[0], pub) || !bytes.Equal(keys[1], other) {
		t.Fatalf("parseKeys = %v, %v", keys, err)
	}
	for _, tc := range []struct {
		name, value string
		want        error
	}{
		{"a seed", "seed:" + b64(seed), ErrSeedNotPublicKey},
		{"no label", b64(pub), ErrPublicKeyShape},
		{"31 bytes", "pub:" + b64(pub[:31]), ErrPublicKeyShape},
		{"not base64", "pub:not base64!", ErrPublicKeyShape},
		{"a line break", "pub:" + b64(pub[:16]) + "\n" + b64(pub[16:]), ErrPublicKeyShape},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys, err := parseKeys("pub:"+b64(other), tc.value)
			if !errors.Is(err, tc.want) || keys != nil {
				t.Fatalf("parseKeys = %v, %v; want %v", keys, err, tc.want)
			}
			if strings.Contains(err.Error(), tc.value) || strings.Contains(err.Error(), b64(seed)) {
				t.Fatal("the error repeats the value")
			}
		})
	}
}

func TestParseSeedTakesOnlyALabelledSeed(t *testing.T) {
	seed, pub := testKey(t, 1)
	b64 := base64.StdEncoding.EncodeToString
	if got, err := ParseSeed("seed:" + b64(seed)); err != nil || !bytes.Equal(got, seed) {
		t.Fatalf("ParseSeed = %v, %v", got, err)
	}
	for _, tc := range []struct {
		name, value string
		want        error
	}{
		{"a public key", "pub:" + b64(pub), ErrPublicKeyNotSeed},
		{"no label", b64(seed), ErrSeedShape},
		{"a 64-byte private key", "seed:" + b64(ed25519.NewKeyFromSeed(seed)), ErrSeedShape},
		{"empty", "", ErrSeedShape},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := ParseSeed(tc.value); !errors.Is(err, tc.want) || got != nil {
				t.Fatalf("ParseSeed = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestEncodedKeysParseBack(t *testing.T) {
	seed, pub := testKey(t, 3)
	gotSeed, err1 := ParseSeed(EncodeSeed(seed))
	gotPub, err2 := ParsePublicKey(EncodePublicKey(pub))
	if err1 != nil || err2 != nil || !bytes.Equal(gotSeed, seed) || !bytes.Equal(gotPub, pub) {
		t.Fatalf("round trip: %v %v", err1, err2)
	}
}

func TestDigest(t *testing.T) {
	seed, pub := testKey(t, 1)
	keys := []ed25519.PublicKey{pub}
	digest1 := strings.Repeat("1", 64)
	digest2 := strings.Repeat("2", 64)
	binarySums := []byte(digest2 + " *kedgr-linux-amd64\n")
	dupSums := []byte(digest1 + "  kedgr-linux-amd64\n" + digest2 + "  kedgr-linux-amd64\n")
	prefixSums := []byte(digest1 + "  kedgr-linux-amd64x\n")

	for _, tc := range []struct {
		name       string
		keys       []ed25519.PublicKey
		version    string
		checksums  []byte
		sig        []byte
		asset      string
		wantDigest string
		wantErr    error
	}{
		{"one line for the asset", keys, "v1.0.0", testSums, Sign(seed, "v1.0.0", testSums), "kedgr-linux-amd64", digest1, nil},
		{"binary-mode line", keys, "v1.0.0", binarySums, Sign(seed, "v1.0.0", binarySums), "kedgr-linux-amd64", digest2, nil},
		{"no line for the asset", keys, "v1.0.0", testSums, Sign(seed, "v1.0.0", testSums), "kedgr-linux-arm64", "", ErrNoEntry},
		{"two lines for the asset", keys, "v1.0.0", dupSums, Sign(seed, "v1.0.0", dupSums), "kedgr-linux-amd64", "", ErrManyEntries},
		{"another version", keys, "v1.0.1", testSums, Sign(seed, "v1.0.0", testSums), "kedgr-linux-amd64", "", ErrSignature},
		{"malformed signature", keys, "v1.0.0", testSums, []byte("not base64!\n"), "kedgr-linux-amd64", "", ErrMalformed},
		{"no keys", nil, "v1.0.0", testSums, Sign(seed, "v1.0.0", testSums), "kedgr-linux-amd64", "", ErrNoKeys},
		{"exact name", keys, "v1.0.0", prefixSums, Sign(seed, "v1.0.0", prefixSums), "kedgr-linux-amd64", "", ErrNoEntry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Digest(tc.keys, tc.version, tc.checksums, tc.sig, tc.asset)
			if !errors.Is(err, tc.wantErr) || got != tc.wantDigest {
				t.Fatalf("Digest = (%q, %v), want (%q, %v)", got, err, tc.wantDigest, tc.wantErr)
			}
		})
	}
}
