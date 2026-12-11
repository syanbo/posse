package app

import (
	"testing"

	"posse/internal/winkfold"
)

func TestWinkfoldAllSVGsParseCleanlyInMyGo(t *testing.T) {
	all := winkfold.All()
	if len(all) != 118 {
		t.Fatalf("got %d avatars, want 118", len(all))
	}
	for _, it := range all {
		svg := winkfoldSVG(it.Ref())
		if svg == nil {
			t.Fatalf("winkfoldSVG(%q) returned nil", it.Ref())
		}
		if unsupported := svg.Unsupported(); len(unsupported) > 0 {
			t.Errorf("avatar %q has unsupported SVG features in mygo: %v", it.ID, unsupported)
		}
		w, h := svg.Size()
		if w <= 0 || h <= 0 {
			t.Errorf("avatar %q invalid size %vx%v", it.ID, w, h)
		}
	}
}
