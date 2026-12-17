package desk

import (
	"path/filepath"
	"testing"
)

func TestSelectMatchingDisplayModeHiDPIAndRefresh(t *testing.T) {
	candidates := []DisplayModeSpec{
		{ID: 1, Width: 1728, Height: 1117, PixelWidth: 1728, PixelHeight: 1117, RefreshRate: 60, Usable: true},
		{ID: 2, Width: 1728, Height: 1117, PixelWidth: 3456, PixelHeight: 2234, RefreshRate: 60, Usable: true},
		{ID: 3, Width: 1728, Height: 1117, PixelWidth: 3456, PixelHeight: 2234, RefreshRate: 120, Usable: true},
		{ID: 4, Width: 1728, Height: 1117, PixelWidth: 3456, PixelHeight: 2234, RefreshRate: 120, Usable: false},
	}
	got, ok := SelectMatchingDisplayMode(candidates, 1728, 1117, true, 120)
	if !ok || got.ID != 3 {
		t.Fatalf("got (%+v, %v), want ID=3", got, ok)
	}
	got, ok = SelectMatchingDisplayMode(candidates, 1728, 1117, true, 60)
	if !ok || got.ID != 2 {
		t.Fatalf("got (%+v, %v), want ID=2", got, ok)
	}
	got, ok = SelectMatchingDisplayMode(candidates, 1728, 1117, false, 60)
	if !ok || got.ID != 1 {
		t.Fatalf("got (%+v, %v), want ID=1", got, ok)
	}
}

func TestDisplayRestoreStoreAndOnlyIfUnchanged(t *testing.T) {
	dir := t.TempDir()
	store := NewDisplayRestoreStore(dir)
	orig := DisplayModeSpec{ID: 10, Width: 2560, Height: 1440, PixelWidth: 5120, PixelHeight: 2880, RefreshRate: 60}
	applied1 := DisplayModeSpec{ID: 11, Width: 1728, Height: 1117, PixelWidth: 3456, PixelHeight: 2234, RefreshRate: 60}
	applied2 := DisplayModeSpec{ID: 12, Width: 1512, Height: 982, PixelWidth: 3024, PixelHeight: 1964, RefreshRate: 60}
	manual := DisplayModeSpec{ID: 13, Width: 1920, Height: 1080, PixelWidth: 3840, PixelHeight: 2160, RefreshRate: 60}

	if err := store.Record("uuid-1", orig, applied1); err != nil {
		t.Fatalf("Record 1: %v", err)
	}
	// 第二次 Match 必须保留最初的 Original，不覆盖成 applied1。
	if err := store.Record("uuid-1", applied1, applied2); err != nil {
		t.Fatalf("Record 2: %v", err)
	}
	gotOrig, gotApplied, ok := store.Get("uuid-1")
	if !ok || !gotOrig.Matches(orig) || !gotApplied.Matches(applied2) {
		t.Fatalf("Get = (%+v, %+v, %v)", gotOrig, gotApplied, ok)
	}

	if !ShouldRestore(applied2, gotOrig, gotApplied, true) {
		t.Fatal("ShouldRestore should be true when current matches applied")
	}
	if ShouldRestore(manual, gotOrig, gotApplied, true) {
		t.Fatal("ShouldRestore must be false when user manually changed mode")
	}
	if !ShouldRestore(manual, gotOrig, gotApplied, false) {
		t.Fatal("ShouldRestore should be true when onlyIfUnchanged is false")
	}

	if err := store.Clear("uuid-1"); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if _, _, ok := NewDisplayRestoreStore(filepath.Clean(dir)).Get("uuid-1"); ok {
		t.Fatal("entry still present after Clear")
	}
}
