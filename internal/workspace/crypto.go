package workspace

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
)

// Keyring encrypts workspaces with AES-256-GCM. New writes use the active key; older keys stay readable,
// and a workspace moves to the active key the next time it is saved.
type Keyring struct {
	active string
	keys   map[string]cipher.AEAD
}

// NewKeyring reads a JSON object {"<id>": "<base64 of 32 bytes>"} and the id to encrypt with.
func NewKeyring(keysJSON, active string) (*Keyring, error) {
	var raw map[string]string
	if err := json.Unmarshal([]byte(keysJSON), &raw); err != nil {
		return nil, errors.New("PAYROLL_ENCRYPTION_KEYS must be a JSON object of key id to base64 key")
	}
	k := &Keyring{active: active, keys: map[string]cipher.AEAD{}}
	for id, enc := range raw {
		key, err := base64.StdEncoding.DecodeString(enc)
		if err != nil || len(key) != 32 || id == "" || len(id) > 64 {
			return nil, fmt.Errorf("PAYROLL_ENCRYPTION_KEYS: key %q must be base64 of 32 bytes (id up to 64 characters)", id)
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		if k.keys[id], err = cipher.NewGCM(block); err != nil {
			return nil, err
		}
	}
	if k.keys[active] == nil {
		return nil, errors.New("PAYROLL_ENCRYPTION_ACTIVE_KEY_ID must name a key of PAYROLL_ENCRYPTION_KEYS")
	}
	return k, nil
}

// aad binds a ciphertext to its row, so swapping tenants or replaying another revision fails.
func aad(tenant string, revision int64) []byte {
	b, _ := json.Marshal([]any{"payroll-workspace", tenant, SchemaVersion, revision})
	return b
}

func (k *Keyring) seal(plain []byte, tenant string, revision int64) (keyID string, nonce, out []byte) {
	nonce = make([]byte, k.keys[k.active].NonceSize())
	rand.Read(nonce) // never fails (crypto/rand)
	return k.active, nonce, k.keys[k.active].Seal(nil, nonce, plain, aad(tenant, revision))
}

func (k *Keyring) open(keyID string, nonce, sealed []byte, tenant string, revision int64) ([]byte, error) {
	aead := k.keys[keyID]
	if aead == nil {
		return nil, fmt.Errorf("workspace is encrypted with unknown key %q", keyID)
	}
	if len(nonce) != aead.NonceSize() {
		return nil, errors.New("workspace nonce is damaged")
	}
	return aead.Open(nil, nonce, sealed, aad(tenant, revision))
}
