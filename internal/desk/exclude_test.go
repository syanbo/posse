package desk

import (
	"slices"
	"testing"
)

func TestPickExcluded(t *testing.T) {
	hit, missing := pickExcluded(
		[]string{"com.apple.finder", "com.apple.iphonesimulator", "com.apple.iphonesimulator", "other"},
		[]string{"com.apple.iphonesimulator", "com.apple.iphonesimulator", "com.missing"},
	)
	if len(hit) != 2 || hit[0] != 1 || hit[1] != 2 {
		t.Fatalf("hit %v", hit)
	}
	if len(missing) != 1 || missing[0] != "com.missing" {
		t.Fatalf("missing %v", missing)
	}
	hit, missing = pickExcluded(nil, []string{"com.apple.iphonesimulator"})
	if len(hit) != 0 || len(missing) != 1 {
		t.Fatalf("empty list hit %v missing %v", hit, missing)
	}
}

func TestNormalizeWindowIDs(t *testing.T) {
	if got := NormalizeWindowIDs(nil); got != nil {
		t.Fatalf("nil -> %v", got)
	}
	if got := NormalizeWindowIDs([]uint32{0, 0}); got != nil {
		t.Fatalf("zeros -> %v", got)
	}
	got := NormalizeWindowIDs([]uint32{30, 0, 10, 30, 20})
	if !slices.Equal(got, []uint32{10, 20, 30}) {
		t.Fatalf("got %v", got)
	}
}

func TestPickExcludedWindows(t *testing.T) {
	hit, missing := pickExcludedWindows(
		[]uint32{101, 102, 103, 104},
		[]string{"com.dengbo.posse", "com.dengbo.posse", "com.apple.iphonesimulator", "com.apple.finder"},
		[]uint32{102},
		[]string{"com.apple.iphonesimulator", "com.missing"},
	)
	// 只排 Posse 的遮罩窗 102（保留主窗 101）和模拟器的窗 103
	if !slices.Equal(hit, []int{1, 2}) {
		t.Fatalf("hit %v, want [1 2]", hit)
	}
	if !slices.Equal(missing, []string{"com.missing"}) {
		t.Fatalf("missing %v", missing)
	}
}
