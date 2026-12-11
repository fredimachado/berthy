package keywrap

import (
	"crypto/x509"
	"errors"
)

// SecretEnd terminates a complete credential frame. Credentials cannot contain NUL.
const SecretEnd = "\x00"

// PrivateBytes encodes a private key for storage on the joining server only.
func (p *Private) PrivateBytes() []byte {
	return x509.MarshalPKCS1PrivateKey(p.key)
}

// ParsePrivate reads the run's private key from its local PKCS#1 file.
func ParsePrivate(der []byte) (*Private, error) {
	key, err := x509.ParsePKCS1PrivateKey(der)
	if err != nil || key.N.BitLen() != Bits || key.E != 65537 {
		return nil, errors.New("not a private wrapping key")
	}
	return &Private{key: key}, nil
}
