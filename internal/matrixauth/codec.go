// SPDX-License-Identifier: GPL-3.0-or-later

package matrixauth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/hkdf"
)

const codecInfo = "butler/matrix-auth/v1"

// Codec seals and opens credential payloads. The encryption key is derived
// from the installation secret with a domain-separated HKDF label, so the
// pickle key itself is never used directly for a second purpose.
type Codec struct {
	aead cipher.AEAD
}

func NewCodec(secret []byte) (*Codec, error) {
	if len(secret) == 0 {
		return nil, errors.New("a secret is required to protect matrix session credentials")
	}
	key := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, secret, nil, []byte(codecInfo)), key); err != nil {
		return nil, fmt.Errorf("derive credential key: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create credential cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create credential AEAD: %w", err)
	}
	return &Codec{aead: aead}, nil
}

func (c *Codec) Seal(cred Credential) (string, error) {
	plain, err := json.Marshal(cred)
	if err != nil {
		return "", fmt.Errorf("encode credential: %w", err)
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate credential nonce: %w", err)
	}
	ciphertext := c.aead.Seal(nonce, nonce, plain, []byte(codecInfo))
	return base64.RawStdEncoding.EncodeToString(ciphertext), nil
}

func (c *Codec) Open(payload string) (Credential, error) {
	raw, err := base64.RawStdEncoding.DecodeString(payload)
	if err != nil || len(raw) < c.aead.NonceSize() {
		return Credential{}, ErrCredentialDecrypt
	}
	nonce, ciphertext := raw[:c.aead.NonceSize()], raw[c.aead.NonceSize():]
	plain, err := c.aead.Open(nil, nonce, ciphertext, []byte(codecInfo))
	if err != nil {
		return Credential{}, ErrCredentialDecrypt
	}
	var cred Credential
	if err := json.Unmarshal(plain, &cred); err != nil {
		return Credential{}, fmt.Errorf("decode stored credential: %w", err)
	}
	return cred, nil
}
