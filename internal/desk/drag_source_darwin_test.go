//go:build darwin

package desk

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/ebitengine/purego/objc"
)

func TestDarwinDragPasteboardUniqueReadFileURL(t *testing.T) {
	if !loadDarwinClipboardAPI() {
		t.Skip("AppKit pasteboard unavailable")
	}
	tmp := t.TempDir()
	f := filepath.Join(tmp, "hello world.txt")
	if err := os.WriteFile(f, []byte("drag test"), 0o644); err != nil {
		t.Fatal(err)
	}
	// macOS /var -> /private/var 规范化以便与 NSURL.filePathURL 对齐
	realFile, err := filepath.EvalSymlinks(f)
	if err != nil {
		t.Fatal(err)
	}

	var uniquePB objc.ID
	pbAPI.mu.Lock()
	pbAPI.withPool(func() {
		uniquePB = pbAPI.send0(pbAPI.clsNSPasteboard, pbAPI.selUniquePasteboard)
		if uniquePB != 0 {
			_ = pbAPI.sendInt64(uniquePB, pbAPI.selClearContents)
			fileURL := (&url.URL{Scheme: "file", Path: realFile}).String()
			data := pbAPI.nsDataFromBytes([]byte(fileURL))
			pbAPI.sendObjObjB(uniquePB, pbAPI.selSetDataForType, data, pbAPI.nsStr("public.file-url"))
		}
	})
	pbAPI.mu.Unlock()
	if uniquePB == 0 {
		t.Fatal("pasteboardWithUniqueName returned 0")
	}
	defer func() {
		pbAPI.mu.Lock()
		pbAPI.withPool(func() {
			pbAPI.sendVoid(uniquePB, pbAPI.selReleaseGlobally)
		})
		pbAPI.mu.Unlock()
	}()

	dp := &darwinDragPasteboard{custom: uniquePB}
	cnt, ok := dp.ChangeCount()
	if !ok {
		t.Fatal("ChangeCount failed")
	}
	snap, rok := dp.ReadFilePaths()
	if !rok || snap.ChangeCount != cnt {
		t.Fatalf("ReadFilePaths = (%+v, %v), want count %d", snap, rok, cnt)
	}
	if len(snap.Paths) != 1 || snap.Paths[0] != realFile {
		t.Fatalf("Paths = %v, want [%q]", snap.Paths, realFile)
	}

	// 同时验证真实系统 NSPasteboardNameDrag 可正常读取 changeCount
	if _, sysOK := SystemDragPasteboard().ChangeCount(); !sysOK {
		t.Fatal("SystemDragPasteboard().ChangeCount() failed")
	}
}
