package keywrap

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
)

const secretAnswerPrefix = "kedgr-secret-wrap/1 ok "

var secretLabel = []byte("kedgr secret wrap v1")

// WrapSecret encrypts a bounded secret for one setup run, separately from encryption keys.
func WrapSecret(publicLine, secret []byte) ([]byte, error) {
	p, err := ParsePublicLine(publicLine)
	if err != nil {
		return nil, err
	}
	if len(secret) < 1 || len(secret) > 256 {
		return nil, ErrPublicKey
	}
	cipher, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, p.key, secret, secretLabel)
	if err != nil {
		return nil, ErrPublicKey
	}
	return []byte(secretAnswerPrefix + base64.StdEncoding.EncodeToString(cipher) + "\n"), nil
}

// UnwrapSecret accepts only secret answers for this run's private key.
func (p *Private) UnwrapSecret(answer []byte) ([]byte, error) {
	secret, _, err := p.unwrap(answer, secretAnswerPrefix, secretLabel, 1, 256)
	return secret, err
}
