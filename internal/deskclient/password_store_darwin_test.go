//go:build darwin

package deskclient

import (
	"crypto/rand"
	"encoding/hex"
	"testing"
)

// TestKeychainPasswordStoreRoundTrip 验证纯 Go Security.framework 钥匙串存取、更新与删除闭环。
func TestKeychainPasswordStoreRoundTrip(t *testing.T) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	svc := "com.dengbo.posse.desk-password.test." + hex.EncodeToString(b[:])
	store := DefaultPasswordStore(svc)
	key := "host-test-001"
	t.Cleanup(func() { store.Forget(key) })

	if store.Has(key) {
		t.Fatalf("expected fresh key not to exist")
	}
	if _, ok := store.Read(key); ok {
		t.Fatalf("expected fresh key read to fail")
	}
	if !store.Save(key, "s3cr3t-密码!") {
		t.Skip("macOS login keychain unavailable in this test environment")
	}
	if !store.Has(key) {
		t.Fatalf("expected Has(key) == true after Save")
	}
	got, ok := store.Read(key)
	if !ok || got != "s3cr3t-密码!" {
		t.Fatalf("Read(key) = (%q, %v), want (%q, true)", got, ok, "s3cr3t-密码!")
	}
	// SecItemUpdate 原地更新验证
	if !store.Save(key, "updated-pw-456") {
		t.Fatalf("expected Save update to succeed")
	}
	got, ok = store.Read(key)
	if !ok || got != "updated-pw-456" {
		t.Fatalf("Read(key) after update = (%q, %v), want (%q, true)", got, ok, "updated-pw-456")
	}
	store.Forget(key)
	if store.Has(key) {
		t.Fatalf("expected Has(key) == false after Forget")
	}
	if _, ok := store.Read(key); ok {
		t.Fatalf("expected Read(key) to fail after Forget")
	}
}
