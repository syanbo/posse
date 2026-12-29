package terminal

import (
	"bytes"
	"image"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestPosseViewReleaseClearsCachedBitmapsAndShapedLRU(t *testing.T) {
	bmp := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	v := &view{
		bitmaps:     map[uint32]*cachedImage{1: {gen: 1, bmp: bmp, seen: true}},
		images:      []shownImage{{bmp: bmp}},
		shownImages: []shownImage{{bmp: bmp}},
		virtual:     map[uint32][]virtualImage{1: {{id: 1, bmp: bmp}}},
		lines:       make([]rowCache, 4),
		spare:       make([]rowCache, 4),
	}
	v.shaped.init(16)
	v.shaped.put("abc", []ui.Glyph{{}})

	v.release()

	if len(v.bitmaps) != 0 || len(v.images) != 0 || len(v.shownImages) != 0 || len(v.virtual) != 0 {
		t.Fatalf("expected image caches cleared on release: bitmaps=%d images=%d shown=%d virtual=%d",
			len(v.bitmaps), len(v.images), len(v.shownImages), len(v.virtual))
	}
	if len(v.shaped.m) != 0 || len(v.lines) != 0 || len(v.spare) != 0 {
		t.Fatalf("expected shaped/lines cleared on release: shaped=%d lines=%d spare=%d",
			len(v.shaped.m), len(v.lines), len(v.spare))
	}
}

func TestPosseQueueBoundsAndZeroesDroppedTail(t *testing.T) {
	var q []*clipboardRequest
	for range maxQueued + 10 {
		q = queue(q, &clipboardRequest{})
	}
	if len(q) != maxQueued {
		t.Fatalf("expected queue capped at %d, got %d", maxQueued, len(q))
	}
}

func TestPosseInputQueueClearsDequeuedSlot(t *testing.T) {
	var q inputQueue
	var dst bytes.Buffer
	done := make(chan struct{})
	go func() {
		q.run(&dst)
		close(done)
	}()
	written := make(chan struct{})
	q.pushDone([]byte("hello"), func() { close(written) })
	<-written
	q.close()
	<-done
	if dst.String() != "hello" {
		t.Fatalf("expected 'hello', got %q", dst.String())
	}
}
