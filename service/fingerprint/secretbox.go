/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
package fingerprint

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

// DataKeyEnv names the environment variable holding the fingerprint data
// key: 32 bytes as standard base64 or hex.
const DataKeyEnv = "FINGERPRINT_DATA_KEY"

const (
	sealedPrefix = "fpenc:v1:"
	// dataKeyInfo is the HKDF info that derives the data key from CRYPTO_SECRET.
	dataKeyInfo  = "new-api fingerprint data v1"
	dataKeySize  = 32
	gcmNonceSize = 12
)

var (
	// ErrDataKeyMissing: neither FINGERPRINT_DATA_KEY nor CRYPTO_SECRET is set.
	ErrDataKeyMissing = common.NewMessage("Fingerprint data key is not configured")
	// ErrDataKeyInvalid: FINGERPRINT_DATA_KEY is not 32 bytes in base64 or hex.
	ErrDataKeyInvalid = common.NewMessage("FINGERPRINT_DATA_KEY must be 32 bytes encoded as base64 or hex")
	// ErrSealedDataInvalid: the text is not a sealed value of this format.
	ErrSealedDataInvalid = common.NewMessage("Encrypted fingerprint data is malformed")
	// ErrSealedDataUnreadable: authentication failed, usually because the
	// data key changed since the value was sealed.
	ErrSealedDataUnreadable = common.NewMessage("Encrypted fingerprint data cannot be decrypted with the configured data key")
)

// DataKey returns the key that seals fingerprint secrets (reference API keys,
// unrevealed probe batches, sentinel identities). FINGERPRINT_DATA_KEY wins;
// without it the key is derived from CRYPTO_SECRET with HKDF-SHA256 (no salt,
// info "new-api fingerprint data v1"), but only when CRYPTO_SECRET comes from
// the environment, since otherwise it may change on restart and the sealed
// data would be lost.
func DataKey() ([]byte, error) {
	if text := strings.TrimSpace(os.Getenv(DataKeyEnv)); text != "" {
		key, err := hex.DecodeString(text)
		if err != nil {
			key, err = base64.StdEncoding.DecodeString(text)
		}
		if err != nil || len(key) != dataKeySize {
			return nil, ErrDataKeyInvalid
		}
		return key, nil
	}
	if common.CryptoSecretFromEnv && common.CryptoSecret != "" {
		return hkdf.Key(sha256.New, []byte(common.CryptoSecret), nil, dataKeyInfo, dataKeySize)
	}
	return nil, ErrDataKeyMissing
}

// DataSubkey derives from the data key the 32-byte key of one purpose:
// HKDF-SHA256 with the data key as the secret, no salt and label as the
// info. Keys of different labels are independent, and none reveals the
// data key.
func DataSubkey(label string) ([]byte, error) {
	key, err := DataKey()
	if err != nil {
		return nil, err
	}
	return hkdf.Key(sha256.New, key, nil, label, dataKeySize)
}

// SecretBox seals values with AES-256-GCM as "fpenc:v1:" followed by the
// standard base64 of a random 12-byte nonce and the ciphertext with its tag.
type SecretBox struct {
	aead cipher.AEAD
}

// NewSecretBox returns a box for a 32-byte key.
func NewSecretBox(key []byte) (*SecretBox, error) {
	if len(key) != dataKeySize {
		return nil, ErrDataKeyInvalid
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &SecretBox{aead: aead}, nil
}

// Seal encrypts plain with a fresh random nonce.
func (b *SecretBox) Seal(plain []byte) (string, error) {
	nonce := make([]byte, gcmNonceSize, gcmNonceSize+len(plain)+b.aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := b.aead.Seal(nonce, nonce, plain, nil)
	return sealedPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// Open decrypts a value made by Seal.
func (b *SecretBox) Open(s string) ([]byte, error) {
	encoded, ok := strings.CutPrefix(s, sealedPrefix)
	if !ok {
		return nil, ErrSealedDataInvalid
	}
	sealed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(sealed) < gcmNonceSize+b.aead.Overhead() {
		return nil, ErrSealedDataInvalid
	}
	plain, err := b.aead.Open(nil, sealed[:gcmNonceSize], sealed[gcmNonceSize:], nil)
	if err != nil {
		return nil, ErrSealedDataUnreadable
	}
	return plain, nil
}

// Seal encrypts plain with the data key (see DataKey).
func Seal(plain []byte) (string, error) {
	box, err := defaultSecretBox()
	if err != nil {
		return "", err
	}
	return box.Seal(plain)
}

// Open decrypts a value sealed with the data key.
func Open(s string) ([]byte, error) {
	box, err := defaultSecretBox()
	if err != nil {
		return nil, err
	}
	return box.Open(s)
}

func defaultSecretBox() (*SecretBox, error) {
	key, err := DataKey()
	if err != nil {
		return nil, err
	}
	return NewSecretBox(key)
}
