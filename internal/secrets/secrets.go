// Package secrets provides symmetric encryption for tokens at rest and
// HMAC signing for cookies, both keyed from the single configured key.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// Box encrypts and signs with keys derived from one master key.
type Box struct {
	aead    cipher.AEAD
	signKey []byte
}

// New derives the encryption and signing keys from a 32-byte master key.
func New(master []byte) (*Box, error) {
	if len(master) != 32 {
		return nil, errors.New("secrets: master key must be 32 bytes")
	}
	encKey := derive(master, "spomory/encrypt")
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead, signKey: derive(master, "spomory/sign")}, nil
}

func derive(master []byte, purpose string) []byte {
	m := hmac.New(sha256.New, master)
	m.Write([]byte(purpose))
	return m.Sum(nil)
}

// Encrypt returns a base64 string of nonce||ciphertext.
func (b *Box) Encrypt(plaintext string) (string, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	ct := b.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.RawURLEncoding.EncodeToString(ct), nil
}

// Decrypt reverses Encrypt.
func (b *Box) Decrypt(encoded string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	ns := b.aead.NonceSize()
	if len(raw) < ns {
		return "", errors.New("secrets: ciphertext too short")
	}
	pt, err := b.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}

// Sign produces a tamper-proof token "value.expiry.signature" valid until exp.
func (b *Box) Sign(value string, exp time.Time) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(value)) + "." + strconv.FormatInt(exp.Unix(), 10)
	return payload + "." + b.mac(payload)
}

// Verify checks a token produced by Sign and returns the embedded value.
func (b *Box) Verify(token string, now time.Time) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", errors.New("secrets: malformed token")
	}
	payload := parts[0] + "." + parts[1]
	if !hmac.Equal([]byte(b.mac(payload)), []byte(parts[2])) {
		return "", errors.New("secrets: bad signature")
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return "", fmt.Errorf("secrets: bad expiry: %w", err)
	}
	if now.Unix() > exp {
		return "", errors.New("secrets: token expired")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (b *Box) mac(s string) string {
	m := hmac.New(sha256.New, b.signKey)
	m.Write([]byte(s))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}
