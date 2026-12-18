package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/internal/update"
)

func TestPosseHdiutilBusyMatchesLocalizedError(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("hdiutil detach /dev/disk10: exit status 16\nhdiutil: couldn't unmount \"disk10\" - Resource busy"), true},
		{errors.New("hdiutil detach /dev/disk10: exit status 16\nhdiutil: couldn't unmount \"disk10\" - 资源忙"), true},
		{errors.New("hdiutil detach /dev/disk10: no such file or directory"), false},
	}
	for _, tc := range cases {
		if got := hdiutilBusy(tc.err); got != tc.want {
			t.Errorf("hdiutilBusy(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestPosseCanParallelTargets(t *testing.T) {
	cases := []struct {
		targets []string
		want    bool
	}{
		{[]string{"darwin/arm64"}, false},
		{[]string{"darwin/arm64", "darwin/amd64"}, true},
		{[]string{"linux/amd64", "linux/arm64"}, true},
		{[]string{"darwin/arm64", "windows/amd64"}, false},
		{[]string{"darwin/arm64", "web"}, false},
		{[]string{"darwin/arm64", "ios"}, false},
	}
	for _, tc := range cases {
		if got := canParallelTargets(tc.targets); got != tc.want {
			t.Errorf("canParallelTargets(%v) = %v, want %v", tc.targets, got, tc.want)
		}
	}
}

func TestPosseFindVerifiedLocalArchiveAndWriteDeltaNoNetwork(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keys := &signingKeys{ed25519: priv}

	root := t.TempDir()
	oldStage := filepath.Join(root, "old-stage")
	oldApp := filepath.Join(oldStage, "Posse.app", "Contents", "MacOS")
	if err := os.MkdirAll(oldApp, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldApp, "Posse"), []byte("old-binary-payload-v1"), 0o755); err != nil {
		t.Fatal(err)
	}

	releaseDir := filepath.Join(root, "build", "release")
	oldTargetDir := filepath.Join(releaseDir, "0.1.90", "darwin-arm64")
	if err := os.MkdirAll(oldTargetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	archiveName := "posse-0.1.90-darwin-arm64.tar.gz"
	archivePath := filepath.Join(oldTargetDir, archiveName)
	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := update.WriteArchive(f, oldStage, []string{"Posse.app"}); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	rawArchive, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(rawArchive)
	sig := update.Sign(priv, digest[:])

	c := &Config{
		Name:       "Posse",
		Identifier: "com.dengbo.posse",
		Version:    "0.1.91",
		Out:        filepath.Join("build", "release", "0.1.91"),
		root:       root,
	}
	base := update.Archive{
		Version:   "0.1.90",
		URL:       "https://posse.shaoyan.uk/" + archiveName,
		Size:      int64(len(rawArchive)),
		Signature: sig,
	}

	got := findVerifiedLocalArchive(c, "darwin-arm64", base, pub)
	if got != archivePath {
		t.Fatalf("findVerifiedLocalArchive() = %q, want %q", got, archivePath)
	}

	// 校验篡改签名或大小不匹配时必须拒绝本地命中
	badSig := base
	badSig.Signature = update.Sign(priv, make([]byte, sha256.Size))
	if got := findVerifiedLocalArchive(c, "darwin-arm64", badSig, pub); got != "" {
		t.Fatalf("findVerifiedLocalArchive(badSig) = %q, want empty", got)
	}
	badSize := base
	badSize.Size++
	if got := findVerifiedLocalArchive(c, "darwin-arm64", badSize, pub); got != "" {
		t.Fatalf("findVerifiedLocalArchive(badSize) = %q, want empty", got)
	}
	// 校验目录穿越必须被拒绝
	escape := base
	escape.Version = "../../etc"
	if got := findVerifiedLocalArchive(c, "darwin-arm64", escape, pub); got != "" {
		t.Fatalf("findVerifiedLocalArchive(escape) = %q, want empty", got)
	}

	// 验证命中本地缓存时 writeDelta 不会发起任何网络请求
	newStage := filepath.Join(root, "new-stage")
	newApp := filepath.Join(newStage, "Posse.app", "Contents", "MacOS")
	if err := os.MkdirAll(newApp, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newApp, "Posse"), []byte("new-binary-payload-v2-changed"), 0o755); err != nil {
		t.Fatal(err)
	}
	deltaOut := filepath.Join(root, "out.delta")
	failGetter := func(context.Context, string) (*http.Response, error) {
		t.Fatalf("archiveGetter should not be called when verified localArchive is provided")
		return nil, errors.New("unexpected network call")
	}
	d, err := writeDelta(
		failGetter,
		keys,
		base,
		archivePath,
		filepath.Join(root, "delta-work"),
		deltaOut,
		update.File{App: c.Identifier, Target: "darwin-arm64", Version: c.Version},
		filepath.Join(newStage, "Posse.app"),
		nil,
	)
	if err != nil {
		t.Fatalf("writeDelta with localArchive failed: %v", err)
	}
	if d.From != "0.1.90" || d.Size <= 0 || d.Signature == "" {
		t.Fatalf("unexpected delta result: %+v", d)
	}
}

func TestPosseStapleRetryableAndFallback(t *testing.T) {
	if !stapleRetryable(errors.New("Error Domain=NSURLErrorDomain Code=-1005")) {
		t.Fatal("expected NSURLErrorDomain -1005 to be retryable")
	}
	if !stapleRetryable(errors.New("xcrun stapler staple Posse.app: exit status 65\nCloudKit query failed: record does not exist")) {
		t.Fatal("expected status 65 / does not exist to be retryable")
	}
	if stapleRetryable(errors.New("xcrun stapler staple Posse.app: invalid signature")) {
		t.Fatal("expected invalid signature not to be retryable")
	}

	// 装订成功时不触发回退公证
	fallbackCalled := false
	err := stapleAppAfterDMGNotaryWith("/tmp/Posse.app",
		func(string) error { return nil },
		func(string) error { fallbackCalled = true; return nil },
	)
	if err != nil || fallbackCalled {
		t.Fatalf("unexpected result err=%v fallbackCalled=%v", err, fallbackCalled)
	}

	// 装订失败时必须自动回退独立公证
	err = stapleAppAfterDMGNotaryWith("/tmp/Posse.app",
		func(string) error { return errors.New("staple failed") },
		func(string) error { fallbackCalled = true; return nil },
	)
	if err != nil || !fallbackCalled {
		t.Fatalf("expected fallback notarize to run, err=%v fallbackCalled=%v", err, fallbackCalled)
	}
}
