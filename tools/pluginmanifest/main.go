// Command pluginmanifest 为官方插件归档生成并签发 Ed25519 ReleaseManifest（posse.<name>-manifest.json）。
package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"posse/internal/plugin"
)

type assetFlags []string

func (a *assetFlags) String() string { return strings.Join(*a, ",") }
func (a *assetFlags) Set(v string) error {
	*a = append(*a, v)
	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "pluginmanifest: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("pluginmanifest", flag.ContinueOnError)
	verify := fs.Bool("verify", false, "verify an existing ReleaseManifest and print asset URLs")
	manifestPath := fs.String("manifest", "", "manifest JSON path (for --verify)")
	id := fs.String("id", "", "plugin id (e.g. posse.android)")
	version := fs.String("version", "", "plugin version (e.g. 0.1.0)")
	baseURL := fs.String("base-url", "", "download base URL without trailing slash")
	pubKey := fs.String("public-key", plugin.DefaultOfficialPublicKey, "expected base64 Ed25519 public key")
	keyFile := fs.String("key-file", "", "path to base64 Ed25519 private key (defaults to MYGO_UPDATER_PRIVATE_KEY env)")
	outPath := fs.String("out", "", "output manifest JSON path")
	var assets assetFlags
	fs.Var(&assets, "asset", "asset mapping <os>-<arch>=<archive-path> (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	if *verify {
		return verifyManifest(*manifestPath, *id, *version, *pubKey)
	}
	if *id == "" || *version == "" || *baseURL == "" || *outPath == "" || len(assets) == 0 {
		return errors.New("required flags: --id, --version, --base-url, --out, and at least one --asset")
	}

	rawKey := os.Getenv("MYGO_UPDATER_PRIVATE_KEY")
	if *keyFile != "" {
		b, err := os.ReadFile(*keyFile)
		if err != nil {
			return err
		}
		rawKey = string(b)
	}
	rawPriv, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rawKey))
	if err != nil || len(rawPriv) != ed25519.PrivateKeySize {
		return errors.New("invalid Ed25519 signing private key")
	}
	priv := ed25519.PrivateKey(rawPriv)
	pub := priv.Public().(ed25519.PublicKey)
	if wantPub := strings.TrimSpace(*pubKey); wantPub != "" {
		if base64.StdEncoding.EncodeToString(pub) != wantPub {
			return errors.New("signing private key does not match --public-key")
		}
	}

	base := strings.TrimRight(strings.TrimSpace(*baseURL), "/")
	assetMap := make(map[string]plugin.ReleaseAsset, len(assets))
	for _, spec := range assets {
		key, archivePath, ok := strings.Cut(spec, "=")
		if !ok || strings.TrimSpace(key) == "" || strings.TrimSpace(archivePath) == "" {
			return fmt.Errorf("invalid --asset %q (want <os>-<arch>=<path>)", spec)
		}
		hashHex, size, err := fileSHA256(archivePath)
		if err != nil {
			return err
		}
		assetMap[strings.TrimSpace(key)] = plugin.ReleaseAsset{
			URL:    base + "/" + filepath.Base(archivePath),
			SHA256: hashHex,
			Size:   size,
		}
	}

	m := plugin.ReleaseManifest{
		ID:      strings.TrimSpace(*id),
		Version: strings.TrimSpace(*version),
		Assets:  assetMap,
	}
	if err := plugin.SignReleaseManifest(&m, priv); err != nil {
		return err
	}
	if err := plugin.VerifyReleaseManifest(m, pub); err != nil {
		return fmt.Errorf("self-verify failed: %w", err)
	}

	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(*outPath), ".plugin-manifest-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, *outPath)
}

func verifyManifest(path, wantID, wantVersion, pubKeyB64 string) error {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(wantID) == "" || strings.TrimSpace(wantVersion) == "" {
		return errors.New("required flags for --verify: --manifest, --id, --version")
	}
	rawPub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pubKeyB64))
	if err != nil || len(rawPub) != ed25519.PublicKeySize {
		return errors.New("invalid Ed25519 public key")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var m plugin.ReleaseManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	if err := plugin.VerifyReleaseManifest(m, ed25519.PublicKey(rawPub)); err != nil {
		return err
	}
	if m.ID != strings.TrimSpace(wantID) {
		return fmt.Errorf("manifest id %q != want %q", m.ID, wantID)
	}
	if m.Version != strings.TrimSpace(wantVersion) {
		return fmt.Errorf("manifest version %q != want %q", m.Version, wantVersion)
	}
	for _, platform := range []string{"darwin-arm64", "darwin-amd64"} {
		a, ok := m.Assets[platform]
		if !ok || strings.TrimSpace(a.URL) == "" || strings.TrimSpace(a.SHA256) == "" {
			return fmt.Errorf("manifest missing required asset %s", platform)
		}
		fmt.Println(a.URL)
	}
	return nil
}

func fileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
