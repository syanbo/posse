package app

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"strings"

	"posse/internal/androiddevice"
)

type androidDropKind int

const (
	dropNone androidDropKind = iota
	dropAPK
	dropMedia
	dropFiles
	dropMixed
)

func classifyAndroidDrop(paths []string) (androidDropKind, []string) {
	var clean []string
	var hasAPK, hasMedia, hasOther bool
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		clean = append(clean, p)
		switch strings.ToLower(filepath.Ext(p)) {
		case ".apk", ".apks", ".apkm", ".xapk":
			hasAPK = true
		case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".heic", ".heif", ".bmp", ".mp4", ".mov", ".mkv", ".webm", ".m4v":
			hasMedia = true
		default:
			hasOther = true
		}
	}
	if len(clean) == 0 {
		return dropNone, nil
	}
	if hasAPK && (hasMedia || hasOther) {
		return dropMixed, clean
	}
	if hasAPK {
		return dropAPK, clean
	}
	if hasMedia && !hasOther {
		return dropMedia, clean
	}
	return dropFiles, clean
}

func (a *app) handleAndroidFileDrop(s *androidMirrorStream, paths []string, toAlbum bool) {
	if !a.canUseDeviceTools(s) || s.tools.busy != nil {
		return
	}
	l := appL()
	kind, files := classifyAndroidDrop(paths)
	switch kind {
	case dropNone:
		return
	case dropMixed:
		a.err = l.AndroidDropMixed()
		return
	case dropAPK:
		a.startAndroidInstall(s, files)
	case dropMedia, dropFiles:
		dir := "/sdcard/Download"
		scan := false
		if kind == dropMedia && toAlbum {
			dir = "/sdcard/Pictures/Posse"
			scan = true
		}
		s.dropBusy = true
		s.setStatus(l.AndroidDropSending())
		a.deviceJob(s, func(ctx context.Context, d androiddevice.Device) (func(), error) {
			if err := d.EnsureDir(ctx, dir); err != nil {
				return func() { s.dropBusy = false }, err
			}
			for _, f := range files {
				if err := d.Upload(ctx, f, dir); err != nil {
					return func() { s.dropBusy = false }, err
				}
				if scan {
					_ = d.ScanMedia(ctx, path.Join(dir, filepath.Base(f)))
				}
			}
			return func() {
				s.dropBusy = false
				s.setStatus(l.AndroidDropSent())
			}, nil
		})
	}
}
