package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func TestPluginManifestSignAndVerify(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	armZip := filepath.Join(dir, "posse.ios-darwin-arm64.zip")
	amdZip := filepath.Join(dir, "posse.ios-darwin-amd64.zip")
	if err := os.WriteFile(armZip, []byte("arm64-zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(amdZip, []byte("amd64-zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(dir, "posse.ios-manifest.json")
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	t.Setenv("MYGO_UPDATER_PRIVATE_KEY", base64.StdEncoding.EncodeToString(priv))

	if err := run([]string{
		"--id", "posse.ios",
		"--version", "0.2.3",
		"--base-url", "https://github.com/syanbo/posse/releases/download/v0.1.91",
		"--public-key", pubB64,
		"--asset", "darwin-arm64=" + armZip,
		"--asset", "darwin-amd64=" + amdZip,
		"--out", outPath,
	}); err != nil {
		t.Fatalf("sign failed: %v", err)
	}

	if err := run([]string{
		"--verify",
		"--manifest", outPath,
		"--id", "posse.ios",
		"--version", "0.2.3",
		"--public-key", pubB64,
	}); err != nil {
		t.Fatalf("verify failed: %v", err)
	}

	if err := run([]string{
		"--verify",
		"--manifest", outPath,
		"--id", "posse.ios",
		"--version", "0.2.4",
		"--public-key", pubB64,
	}); err == nil {
		t.Fatalf("verify should fail on version mismatch")
	}

	if err := run([]string{
		"--verify",
		"--manifest", outPath,
		"--id", "posse.android",
		"--version", "0.2.3",
		"--public-key", pubB64,
	}); err == nil {
		t.Fatalf("verify should fail on id mismatch")
	}
}
