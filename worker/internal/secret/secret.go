// Package secret decrypts values the web app sealed with src/lib/crypto.ts:
//
//	v1.<iv>.<authTag>.<ciphertext>   (each segment base64, AES-256-GCM)
//
// Both sides read the same MCP_TOKEN_ENCRYPTION_KEY, so they must stay in sync.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

const (
	version  = "v1"
	keyBytes = 32
	ivBytes  = 12
)

type Key struct{ aead cipher.AEAD }

// ParseKey reads the base64 key from the environment variable's value.
func ParseKey(encoded string) (*Key, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, fmt.Errorf("MCP_TOKEN_ENCRYPTION_KEY is not valid base64: %w", err)
	}
	if len(raw) != keyBytes {
		return nil, fmt.Errorf("MCP_TOKEN_ENCRYPTION_KEY must decode to %d bytes, got %d", keyBytes, len(raw))
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithNonceSize(block, ivBytes)
	if err != nil {
		return nil, err
	}
	return &Key{aead: aead}, nil
}

var errMalformed = errors.New("malformed encrypted value")

func (k *Key) Decrypt(envelope string) (string, error) {
	parts := strings.Split(envelope, ".")
	if len(parts) != 4 || parts[0] != version {
		return "", errMalformed
	}
	var decoded [3][]byte
	for i, part := range parts[1:] {
		b, err := base64.StdEncoding.DecodeString(part)
		if err != nil || len(b) == 0 {
			return "", errMalformed
		}
		decoded[i] = b
	}
	iv, tag, ciphertext := decoded[0], decoded[1], decoded[2]
	if len(iv) != ivBytes {
		return "", errMalformed
	}
	// Node keeps the auth tag separate; Go expects it appended.
	plain, err := k.aead.Open(nil, iv, append(ciphertext, tag...), nil)
	if err != nil {
		return "", errors.New("could not decrypt: wrong key or tampered value")
	}
	return string(plain), nil
}
