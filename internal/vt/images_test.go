package vt

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

func testPNG(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newImageTerm(t *testing.T, cols, rows int, onReply func([]byte)) *Terminal {
	t.Helper()
	term, err := NewTerminal(cols, rows, Effects{
		WritePTY: onReply,
		Size: func() (int, int, int, int) {
			return cols, rows, 8, 16
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	term.SetScrollback(4 << 20)
	term.SetImageLimit(32 << 20)
	if err := term.Resize(cols, rows, 8, 16); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(term.Free)
	return term
}

func TestKittyQueryResponses(t *testing.T) {
	loadLib(t)
	var replies []string
	term := newImageTerm(t, 80, 24, func(p []byte) {
		replies = append(replies, string(p))
	})

	// 直传 RGB 与 PNG 均应返回 OK，本地文件路径（t=f）应被拒绝，防止跨端丢图。
	term.Write([]byte("\x1b_Gi=31,s=1,v=1,a=q,t=d,f=24;AAAA\x1b\\"))
	pngB64 := base64.StdEncoding.EncodeToString(testPNG(t, 1, 1, color.NRGBA{R: 10, G: 20, B: 30, A: 255}))
	term.Write([]byte("\x1b_Gi=32,a=q,t=d,f=100;" + pngB64 + "\x1b\\"))
	term.Write([]byte("\x1b_Gi=33,s=1,v=1,a=q,t=f,f=32;L3RtcC94\x1b\\"))

	if len(replies) != 3 {
		t.Fatalf("replies = %q, want 3 replies", replies)
	}
	if replies[0] != "\x1b_Gi=31;OK\x1b\\" {
		t.Fatalf("t=d f=24 reply = %q, want OK", replies[0])
	}
	if replies[1] != "\x1b_Gi=32;OK\x1b\\" {
		t.Fatalf("t=d f=100 reply = %q, want OK", replies[1])
	}
	if !strings.Contains(replies[2], "EINVAL") && !strings.Contains(replies[2], "ENOTSUP") {
		t.Fatalf("t=f reply = %q, want unsupported error", replies[2])
	}
}

func collectPlacements(t *Terminal) []Placement {
	var out []Placement
	t.Placements(func(pl Placement) {
		out = append(out, pl)
	})
	return out
}

func TestSnapshotRestoresNormalPlacementViewportAndScrollback(t *testing.T) {
	loadLib(t)
	pngB64 := base64.StdEncoding.EncodeToString(testPNG(t, 16, 32, color.NRGBA{R: 0x33, G: 0x66, B: 0x99, A: 0xff}))

	o := newImageTerm(t, 80, 12, nil)
	// 先写入一行文字，再在第 2 行放置 OpenCode 风格的普通 PNG 图片（a=T,t=d,f=100）
	o.Write([]byte("before image\r\n"))
	o.Write([]byte("\x1b[4C"))
	o.Write([]byte(fmt.Sprintf("\x1b_Ga=T,t=d,f=100,i=7,p=3,c=4,r=2,C=1,q=2;%s\x1b\\", pngB64)))
	// 再写 15 行把图片顶入回滚区，同时在当前视口放第二张图片
	o.Write([]byte("\r\n" + lines(15)))
	o.Write([]byte("in viewport\r\n"))
	o.Write([]byte(fmt.Sprintf("\x1b_Ga=T,t=d,f=100,i=9,p=5,c=3,r=2,C=1,q=2;%s\x1b\\", pngB64)))
	o.Write([]byte("\r\nafter"))

	origPls := collectPlacements(o)
	t.Logf("orig placements (total=%d): %+v", o.Scrollbar().Total, origPls)
	if len(origPls) != 2 {
		t.Fatalf("orig placements = %d, want 2: %+v", len(origPls), origPls)
	}

	snap := o.Snapshot()
	r := newImageTerm(t, 80, 12, nil)
	r.Write(snap)

	if lo, lr := screenLayout(o), screenLayout(r); lo != lr {
		t.Fatalf("screen layout differs\norig:\n%s\nrestored:\n%s", lo, lr)
	}
	gotPls := collectPlacements(r)
	t.Logf("restored placements (total=%d): %+v", r.Scrollbar().Total, gotPls)
	if len(gotPls) != len(origPls) {
		t.Fatalf("restored placements = %d, want %d: %+v", len(gotPls), len(origPls), gotPls)
	}
	byID := map[uint32]Placement{}
	for _, pl := range gotPls {
		byID[pl.ImageID] = pl
	}
	for _, want := range origPls {
		got, ok := byID[want.ImageID]
		if !ok {
			t.Fatalf("missing image %d in restored placements %+v", want.ImageID, gotPls)
		}
		if got.ID != want.ID || got.Col != want.Col || got.Row != want.Row || got.Visible != want.Visible ||
			got.ParamCols != want.ParamCols || got.ParamRows != want.ParamRows || got.Z != want.Z {
			t.Fatalf("placement %d differs:\nwant: %+v\ngot:  %+v", want.ImageID, want, got)
		}
		origImg, ok1 := o.Image(want.ImageID)
		gotImg, ok2 := r.Image(want.ImageID)
		if !ok1 || !ok2 {
			t.Fatalf("image %d presence orig=%v restored=%v", want.ImageID, ok1, ok2)
		}
		if gotImg.Width != origImg.Width || gotImg.Height != origImg.Height || !bytes.Equal(gotImg.Pixels, origImg.Pixels) {
			t.Fatalf("image %d pixels differ: orig=%dx%d(%dB) got=%dx%d(%dB)", want.ImageID, origImg.Width, origImg.Height, len(origImg.Pixels), gotImg.Width, gotImg.Height, len(gotImg.Pixels))
		}
	}
}

func TestSnapshotRestoresVirtualPlacementAndPlaceholders(t *testing.T) {
	loadLib(t)
	pngB64 := base64.StdEncoding.EncodeToString(testPNG(t, 24, 24, color.NRGBA{R: 0xaa, G: 0x22, B: 0x44, A: 0xff}))

	o := newImageTerm(t, 80, 12, nil)
	// Claude Code / Antigravity 风格：a=T,U=1 虚拟放置 + U+10EEEE（前景色=imageID，下划线色=placementID，变音符=行/列）
	o.Write([]byte("Read 1 file\r\n"))
	o.Write([]byte(fmt.Sprintf("\x1b_Ga=T,U=1,t=d,f=100,i=42,p=7,c=2,r=2,q=2;%s\x1b\\", pngB64)))
	// U+0305 = 0, U+030D = 1
	o.Write([]byte("\x1b[38;5;42;58;5;7m\U0010EEEE\u0305\u0305\U0010EEEE\u0305\u030d\x1b[0m\r\n"))
	o.Write([]byte("\x1b[38;5;42;58;5;7m\U0010EEEE\u030d\u0305\U0010EEEE\u030d\u030d\x1b[0m\r\n"))

	snap := o.Snapshot()
	r := newImageTerm(t, 80, 12, nil)
	r.Write(snap)

	if lo, lr := screenLayout(o), screenLayout(r); lo != lr {
		t.Fatalf("virtual placement layout differs\norig:\n%s\nrestored:\n%s", lo, lr)
	}
	pls := collectPlacements(r)
	if len(pls) != 1 {
		t.Fatalf("restored virtual placements = %+v, want 1", pls)
	}
	pl := pls[0]
	if !pl.Virtual || pl.ImageID != 42 || pl.ID != 7 || pl.ParamCols != 2 || pl.ParamRows != 2 {
		t.Fatalf("virtual placement = %+v, want virtual id=42 p=7 c=2 r=2", pl)
	}
	// 验证占位格的组合变音符与下划线色在快照往返后完好保留
	ref, ok := r.CellAt(1, 2)
	if !ok {
		t.Fatal("missing placeholder cell at (1,2)")
	}
	text, _ := r.RowText(2)
	if !strings.Contains(string(text), "\U0010EEEE\u030d\u030d") {
		t.Fatalf("placeholder diacritics lost: row2=%q (ref=%+v)", string(text), ref)
	}
	img, ok := r.Image(42)
	if !ok || img.Width != 24 || img.Height != 24 {
		t.Fatalf("virtual image = (%+v, %v), want 24x24", img, ok)
	}
}

func TestSnapshotRestoresImageOnlyScreenAndRowBlank(t *testing.T) {
	loadLib(t)
	pngB64 := base64.StdEncoding.EncodeToString(testPNG(t, 8, 16, color.NRGBA{R: 0x11, G: 0xee, B: 0x55, A: 0xff}))

	o := newImageTerm(t, 40, 10, nil)
	o.Write([]byte("\x1b[3;5H"))
	o.Write([]byte(fmt.Sprintf("\x1b_Ga=T,t=d,f=100,i=11,c=2,r=2,C=1,q=2;%s\x1b\\", pngB64)))

	if o.RowBlank(2) || o.RowBlank(3) {
		t.Fatalf("rows covered by image reported blank: row2=%v row3=%v", o.RowBlank(2), o.RowBlank(3))
	}
	if !o.RowBlank(0) || !o.RowBlank(5) {
		t.Fatalf("empty rows reported non-blank: row0=%v row5=%v", o.RowBlank(0), o.RowBlank(5))
	}

	r := newImageTerm(t, 40, 10, nil)
	r.Write(o.Snapshot())
	pls := collectPlacements(r)
	if len(pls) != 1 || pls[0].ImageID != 11 || pls[0].Col != 4 || pls[0].Row != 2 {
		t.Fatalf("image-only snapshot placements = %+v, want id=11 at (4,2)", pls)
	}
}

func TestSnapshotSoftWrapContinuationWithNormalPlacement(t *testing.T) {
	loadLib(t)
	pngB64 := base64.StdEncoding.EncodeToString(testPNG(t, 8, 16, color.NRGBA{R: 0x44, G: 0xaa, B: 0x22, A: 0xff}))

	cases := []struct {
		name  string
		input string
	}{
		{
			name:  "full row soft wrap",
			input: "abcdefghijklmnoNEXT\r\x1b_Ga=T,t=d,f=100,i=15,p=2,c=2,r=2,C=1,q=2;" + pngB64 + "\x1b\\",
		},
		{
			name:  "wide spacer head soft wrap",
			input: "abcdefghijklmn你xyz\r\x1b_Ga=T,t=d,f=100,i=16,p=3,c=2,r=2,C=1,q=2;" + pngB64 + "\x1b\\",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := newImageTerm(t, 15, 6, nil)
			o.Write([]byte(tc.input))
			r := newImageTerm(t, 15, 6, nil)
			r.Write(o.Snapshot())
			if lo, lr := screenLayout(o), screenLayout(r); lo != lr {
				t.Fatalf("soft-wrap layout differs\norig:\n%s\nrestored:\n%s", lo, lr)
			}
			origPls, gotPls := collectPlacements(o), collectPlacements(r)
			if len(gotPls) != 1 || len(origPls) != 1 {
				t.Fatalf("placements orig=%+v got=%+v", origPls, gotPls)
			}
			if gotPls[0].Row != origPls[0].Row || gotPls[0].Col != origPls[0].Col || gotPls[0].ImageID != origPls[0].ImageID {
				t.Fatalf("placement differs: want %+v, got %+v", origPls[0], gotPls[0])
			}
		})
	}
}

func TestSnapshotSkipsUnreferencedVirtualPlacement(t *testing.T) {
	loadLib(t)
	pngB64 := base64.StdEncoding.EncodeToString(testPNG(t, 16, 16, color.NRGBA{R: 0x88, G: 0x11, B: 0x22, A: 0xff}))

	o := newImageTerm(t, 40, 8, nil)
	o.Write([]byte(fmt.Sprintf("\x1b_Ga=T,U=1,t=d,f=100,i=99,p=1,c=2,r=2,q=2;%s\x1b\\", pngB64)))
	// 仅上传虚拟放置、网格中没有对应的 U+10EEEE 引用时，快照不应重复序列化死图。
	o.Write([]byte("plain text only\r\n"))

	snap := o.Snapshot()
	if bytes.Contains(snap, []byte("a=t,f=100,i=99")) || bytes.Contains(snap, []byte("a=p,U=1,i=99")) {
		t.Fatalf("unreferenced virtual placement leaked into snapshot")
	}
}

func TestDecodePNGRejectsOversizedHeader(t *testing.T) {
	loadLib(t)
	// 构造 4000x4000（RGBA = 64 MiB > 32 MiB Daemon 上限）的 PNG 头，确保 decodePNG 在预检阶段直接拒绝。
	var hdr []byte
	hdr = append(hdr, 0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a)
	hdr = append(hdr, 0, 0, 0, 13, 'I', 'H', 'D', 'R')
	hdr = append(hdr, 0, 0, 0x0f, 0xa0, 0, 0, 0x0f, 0xa0) // 4000 x 4000
	hdr = append(hdr, 8, 6, 0, 0, 0, 0, 0, 0, 0)
	b64 := base64.StdEncoding.EncodeToString(hdr)

	var replies []string
	term := newImageTerm(t, 40, 10, func(p []byte) {
		replies = append(replies, string(p))
	})
	term.Write([]byte("\x1b_Gi=88,a=q,t=d,f=100;" + b64 + "\x1b\\"))
	if len(replies) == 0 || strings.Contains(replies[0], ";OK") {
		t.Fatalf("oversized PNG header unexpectedly accepted: %q", replies)
	}
}
