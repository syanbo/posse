//go:build darwin

package desk

import (
	"github.com/ebitengine/purego/objc"
)

type darwinDragPasteboard struct {
	// custom 为 0 时使用系统 NSPasteboardNameDrag（"Apple CFPasteboard drag"）；测试可传入独立 pasteboardWithUniqueName。
	custom objc.ID
}

// SystemDragPasteboard 返回 macOS 系统拖拽剪贴板后端（NSPasteboardNameDrag）。
func SystemDragPasteboard() DragPasteboardBackend {
	return &darwinDragPasteboard{}
}

func (d *darwinDragPasteboard) targetLocked() objc.ID {
	if d.custom != 0 {
		return d.custom
	}
	name := pbAPI.dragPasteboardName
	if name == 0 {
		name = pbAPI.nsStr("Apple CFPasteboard drag")
	}
	if name == 0 {
		return 0
	}
	return pbAPI.sendObj(pbAPI.clsNSPasteboard, pbAPI.selPasteboardWithName, name)
}

func (d *darwinDragPasteboard) ChangeCount() (int64, bool) {
	if !loadDarwinClipboardAPI() {
		return 0, false
	}
	pbAPI.mu.Lock()
	defer pbAPI.mu.Unlock()
	var cnt int64
	var ok bool
	pbAPI.withPool(func() {
		pb := d.targetLocked()
		if pb == 0 {
			return
		}
		cnt = pbAPI.sendInt64(pb, pbAPI.selChangeCount)
		ok = true
	})
	return cnt, ok
}

// ReadFilePaths 从 NSPasteboardNameDrag 读取本次系统拖拽携带的文件路径列表，
// 优先通过 NSURL.filePathURL 解析 macOS Finder 的 file:///.file/id=... 引用路径。
func (d *darwinDragPasteboard) ReadFilePaths() (DragSourceSnapshot, bool) {
	if !loadDarwinClipboardAPI() {
		return DragSourceSnapshot{}, false
	}
	pbAPI.mu.Lock()
	defer pbAPI.mu.Unlock()
	var snap DragSourceSnapshot
	var ok bool
	pbAPI.withPool(func() {
		pb := d.targetLocked()
		if pb == 0 {
			return
		}
		snap.ChangeCount = pbAPI.sendInt64(pb, pbAPI.selChangeCount)
		ok = true

		seen := map[string]bool{}
		add := func(p string) {
			if p == "" || seen[p] || len(snap.Paths) >= MaxDropTopItems {
				return
			}
			seen[p] = true
			snap.Paths = append(snap.Paths, p)
		}

		if items := pbAPI.send0(pb, pbAPI.selPasteboardItems); items != 0 && pbAPI.clsNSURL != 0 {
			tFileURL := pbAPI.nsStr("public.file-url")
			n := pbAPI.sendUintptr(items, pbAPI.selCount)
			for i := range n {
				if len(snap.Paths) >= MaxDropTopItems {
					break
				}
				it := pbAPI.sendAtIndex(items, pbAPI.selObjectAtIndex, i)
				if it == 0 {
					continue
				}
				rawURL := pbAPI.sendObj(it, pbAPI.selStringForType, tFileURL)
				if rawURL == 0 {
					continue
				}
				u := pbAPI.sendObj(pbAPI.clsNSURL, pbAPI.selURLWithString, rawURL)
				if u == 0 {
					continue
				}
				if resolved := pbAPI.send0(u, pbAPI.selFilePathURL); resolved != 0 {
					u = resolved
				}
				add(pbAPI.goStrMax(pbAPI.send0(u, pbAPI.selPath), 4096))
			}
		}
		if len(snap.Paths) == 0 {
			if arr := pbAPI.sendObj(pb, pbAPI.selPropertyListForType, pbAPI.nsStr("NSFilenamesPboardType")); arr != 0 {
				n := pbAPI.sendUintptr(arr, pbAPI.selCount)
				for i := range n {
					if len(snap.Paths) >= MaxDropTopItems {
						break
					}
					add(pbAPI.goStrMax(pbAPI.sendAtIndex(arr, pbAPI.selObjectAtIndex, i), 4096))
				}
			}
		}
	})
	return snap, ok
}
