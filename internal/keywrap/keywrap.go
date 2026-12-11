// Package keywrap carries an encryption key encrypted for one setup run.
package keywrap

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"errors"
)

const Bits = 3072
const UnsettledLine = "kedgr-key-wrap/1 unsettled\n"
const answerPrefix = "kedgr-key-wrap/1 ok "

var (
	ErrPublicKey = errors.New("not a wrapping key")
	ErrAnswer    = errors.New("not a wrapped key")
	ErrUnsettled = errors.New("the server's key rotation is not finished")
)
var label = []byte("kedgr key copy v1")

type Private struct{ key *rsa.PrivateKey }

func Generate() (*Private, error) {
	k, err := rsa.GenerateKey(rand.Reader, Bits)
	if err != nil {
		return nil, err
	}
	return &Private{key: k}, nil
}
func (p *Private) PublicLine() []byte {
	der, _ := x509.MarshalPKIXPublicKey(&p.key.PublicKey) //nolint:errcheck // Generated RSA public keys are supported by PKIX marshaling.
	return append([]byte(base64.StdEncoding.EncodeToString(der)), '\n')
}
func line(b []byte) ([]byte, bool) {
	if len(b) > 1024 {
		return nil, false
	}
	if bytes.HasSuffix(b, []byte("\n")) {
		b = bytes.TrimSuffix(b, []byte("\n"))
		b = bytes.TrimSuffix(b, []byte("\r"))
	}
	if bytes.ContainsAny(b, "\r\n") {
		return nil, false
	}
	return b, true
}

// Public is a validated wrapping key.
type Public struct{ key *rsa.PublicKey }

// ParsePublicLine validates the canonical public key before the server reads its key file.
func ParsePublicLine(publicLine []byte) (*Public, error) {
	b, ok := line(publicLine)
	if !ok {
		return nil, ErrPublicKey
	}
	der, err := base64.StdEncoding.Strict().DecodeString(string(b))
	if err != nil {
		return nil, ErrPublicKey
	}
	parsed, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, ErrPublicKey
	}
	pub, ok := parsed.(*rsa.PublicKey)
	if !ok || pub.N.BitLen() != Bits || pub.N.Bit(0) == 0 || pub.E != 65537 {
		return nil, ErrPublicKey
	}
	canonical, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil || !bytes.Equal(der, canonical) {
		return nil, ErrPublicKey
	}
	return &Public{key: pub}, nil
}

// Wrap encrypts a key using a previously validated wrapping key.
func (p *Public) Wrap(key []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, ErrPublicKey
	}
	cipher, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, p.key, key, label)
	if err != nil {
		return nil, ErrPublicKey
	}
	return []byte(answerPrefix + base64.StdEncoding.EncodeToString(cipher) + "\n"), nil
}

// Wrap validates a public key and encrypts a key for it.
func Wrap(publicLine, key []byte) ([]byte, error) {
	p, err := ParsePublicLine(publicLine)
	if err != nil {
		return nil, err
	}
	return p.Wrap(key)
}
func (p *Private) Unwrap(answer []byte) ([]byte, error) {
	b, ok := line(answer)
	if ok && string(b) == "kedgr-key-wrap/1 unsettled" {
		return nil, ErrUnsettled
	}
	key, _, err := p.unwrap(answer, answerPrefix, label, 32, 32)
	return key, err
}

// unwrap reports its failing layer to the test-only hook, never to callers.
func (p *Private) unwrap(answer []byte, prefix string, oaepLabel []byte, minSize, maxSize int) ([]byte, string, error) {
	b, ok := line(answer)
	if !ok {
		return nil, "line", ErrAnswer
	}
	if !bytes.HasPrefix(b, []byte(prefix)) {
		return nil, "prefix", ErrAnswer
	}
	cipher, err := base64.StdEncoding.Strict().DecodeString(string(b[len(prefix):]))
	if err != nil || len(cipher) != Bits/8 {
		return nil, "cipher", ErrAnswer
	}
	value, err := rsa.DecryptOAEP(sha256.New(), rand.Reader, p.key, cipher, oaepLabel)
	if err != nil {
		clear(value)
		return nil, "oaep", ErrAnswer
	}
	if len(value) < minSize || len(value) > maxSize {
		clear(value)
		return nil, "length", ErrAnswer
	}
	return value, "", nil
}
