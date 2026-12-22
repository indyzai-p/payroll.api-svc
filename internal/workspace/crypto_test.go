package workspace

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func TestKeyringBindsTenantAndRevision(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	k, err := NewKeyring(`{"k1":"`+key+`"}`, "k1")
	if err != nil {
		t.Fatal(err)
	}
	id, nonce, sealed := k.seal([]byte("salary"), "a", 2)
	if plain, err := k.open(id, nonce, sealed, "a", 2); err != nil || string(plain) != "salary" {
		t.Fatalf("open: %q %v", plain, err)
	}
	if _, err := k.open(id, nonce, sealed, "b", 2); err == nil {
		t.Error("another tenant's row opened")
	}
	if _, err := k.open(id, nonce, sealed, "a", 3); err == nil {
		t.Error("a replayed revision opened")
	}
	for _, bad := range [][2]string{{"", "k1"}, {`{"k1":"c2hvcnQ="}`, "k1"}, {`{"k1":"` + key + `"}`, "k2"}} {
		if _, err := NewKeyring(bad[0], bad[1]); err == nil {
			t.Errorf("keyring %v accepted", bad)
		}
	}
}
