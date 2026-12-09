package botavatar

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizePreservesAlphaAndCropsSquare(t *testing.T) {
	// 400x200 宽图：左右纯红、中间 200x200 区域左上透明、右下绿色，验证居中裁正方 + 保留透明底
	src := image.NewNRGBA(image.Rect(0, 0, 400, 200))
	for y := range 200 {
		for x := range 400 {
			switch {
			case x < 100 || x >= 300:
				src.SetNRGBA(x, y, color.NRGBA{R: 255, A: 255})
			case x < 200 && y < 100:
				src.SetNRGBA(x, y, color.NRGBA{A: 0})
			default:
				src.SetNRGBA(x, y, color.NRGBA{G: 200, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	out, err := Normalize(buf.Bytes())
	if err != nil {
		t.Fatalf("Normalize PNG: %v", err)
	}
	img, format, err := image.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode output: %v", err)
	}
	if format != "png" {
		t.Fatalf("format = %q, want png", format)
	}
	if img.Bounds().Dx() != 200 || img.Bounds().Dy() != 200 {
		t.Fatalf("size = %v, want 200x200", img.Bounds())
	}
	// 左上角应保持透明（未垫白底）
	if _, _, _, a := img.At(10, 10).RGBA(); a != 0 {
		t.Fatalf("top-left alpha = %d, want 0 (transparent)", a)
	}
	// 右下角应为绿色不透明
	r, g, _, a := img.At(180, 180).RGBA()
	if a == 0 || g <= r {
		t.Fatalf("bottom-right color = (%d,%d,a=%d), want opaque green", r, g, a)
	}
}

func TestNormalizeScalesDownAndSupportsJPEGAndGIF(t *testing.T) {
	big := image.NewRGBA(image.Rect(0, 0, 600, 400))
	var jbuf bytes.Buffer
	if err := jpeg.Encode(&jbuf, big, nil); err != nil {
		t.Fatal(err)
	}
	out, err := Normalize(jbuf.Bytes())
	if err != nil {
		t.Fatalf("Normalize JPEG: %v", err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil || format != "png" || cfg.Width != Side || cfg.Height != Side {
		t.Fatalf("JPEG normalized = %s %dx%d err=%v, want png %dx%d", format, cfg.Width, cfg.Height, err, Side, Side)
	}

	pal := color.Palette{color.Transparent, color.RGBA{B: 255, A: 255}}
	gimg := image.NewPaletted(image.Rect(0, 0, 64, 64), pal)
	gimg.SetColorIndex(32, 32, 1)
	var gbuf bytes.Buffer
	if err := gif.Encode(&gbuf, gimg, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Normalize(gbuf.Bytes()); err != nil {
		t.Fatalf("Normalize GIF: %v", err)
	}
}

func TestSaveReadPruneAndLegacyMigration(t *testing.T) {
	home := t.TempDir()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	img.SetNRGBA(0, 0, color.NRGBA{R: 10, G: 20, B: 30, A: 255})
	aBytes, err := NormalizeImage(img)
	if err != nil {
		t.Fatal(err)
	}
	img.SetNRGBA(0, 0, color.NRGBA{R: 40, G: 50, B: 60, A: 255})
	bBytes, err := NormalizeImage(img)
	if err != nil {
		t.Fatal(err)
	}
	shaA, err := Save(home, aBytes)
	if err != nil || !ValidSHA(shaA) {
		t.Fatalf("Save A: sha=%q err=%v", shaA, err)
	}
	shaB, err := Save(home, bBytes)
	if err != nil || shaA == shaB {
		t.Fatalf("Save B: sha=%q err=%v", shaB, err)
	}
	if !Has(home, shaA) || !Has(home, shaB) {
		t.Fatal("expected both saved avatars to exist")
	}
	got, err := Read(home, shaA)
	if err != nil || !bytes.Equal(got, aBytes) {
		t.Fatalf("Read A mismatch: err=%v len=%d", err, len(got))
	}
	if _, err := Read(home, "../evil"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Read invalid sha = %v, want ErrNotExist", err)
	}
	if err := Prune(home, map[string]bool{shaA: true}); err != nil {
		t.Fatal(err)
	}
	if !Has(home, shaA) || Has(home, shaB) {
		t.Fatalf("after prune: hasA=%v hasB=%v", Has(home, shaA), Has(home, shaB))
	}

	// 验证旧版 role-avatars 目录自动回退读取与平滑迁移
	legacyHome := t.TempDir()
	if err := os.MkdirAll(LegacyDir(legacyHome), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(LegacyDir(legacyHome), shaA+".png"), aBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if !Has(legacyHome, shaA) {
		t.Fatal("expected Has to fall back to legacy role-avatars")
	}
	MigrateLegacy(legacyHome)
	if _, err := os.Stat(Path(legacyHome, shaA)); err != nil {
		t.Fatalf("expected migrated file in bot-avatars: %v", err)
	}
}
