package app

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"posse/internal/errtext"
)

const androidPreviewDuration = 6 * time.Second

// androidScreenshotDir 可由单测覆盖，默认归档到 ~/Downloads/Posse（自动创建），避免散落桌面。
var androidScreenshotDir = func() string {
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		dir := filepath.Join(home, "Downloads", "Posse")
		if os.MkdirAll(dir, 0755) == nil {
			return dir
		}
		downloads := filepath.Join(home, "Downloads")
		if st, err := os.Stat(downloads); err == nil && st.IsDir() {
			return downloads
		}
	}
	return os.TempDir()
}

type androidSavedPreview struct {
	path      string
	name      string
	thumb     *ui.Bitmap
	pngBytes  []byte
	isVideo   bool
	remaining time.Duration
	lastTick  time.Time
}

func androidPreviewDragData(pv *androidSavedPreview) transfer.Data {
	if pv == nil || pv.path == "" {
		return transfer.Data{}
	}
	var reps []transfer.Representation
	if files, err := transfer.FileData(pv.path); err == nil {
		for _, f := range []transfer.Format{transfer.FileList, transfer.URIList} {
			if b, err := files.Read(f); err == nil && len(b) > 0 {
				reps = append(reps, transfer.Bytes(f, b))
			}
		}
	}
	if !pv.isVideo && len(pv.pngBytes) > 0 {
		reps = append(reps, transfer.Bytes(transfer.PNG, pv.pngBytes))
	}
	if len(reps) == 0 {
		return transfer.TextData(pv.path)
	}
	return transfer.New(transfer.NewItem(reps...))
}

func (a *app) showAndroidSavedPreview(s *androidMirrorStream, filePath string, img *image.RGBA, pngBytes []byte, isVideo bool) {
	if s == nil || filePath == "" {
		return
	}
	var thumb *ui.Bitmap
	if img != nil {
		thumb = ui.NewBitmap(img)
	}
	s.preview = &androidSavedPreview{
		path:      filePath,
		name:      filepath.Base(filePath),
		thumb:     thumb,
		pngBytes:  pngBytes,
		isVideo:   isVideo,
		remaining: androidPreviewDuration,
		lastTick:  time.Now(),
	}
	if s.invalidate != nil {
		s.invalidate()
	}
}

func (a *app) drawAndroidSavedPreview(c *ui.Context, s *androidMirrorStream) {
	pv := s.preview
	if pv == nil {
		return
	}
	m := L(c)
	t := c.Theme()
	p := colors(t)
	card := ui.Row(c.Key("android-preview-card")).Absolute().Left(pageGap).Bottom(pageGap).
		Padding(8).Gap(8).Radius(rCard).Background(p.raised).AlignItems(ui.Center)
	elevFloat(c, card)
	// 整张浮卡均可直接拖动到 Posse 终端（pathDrag）或外部 macOS 应用输入框（DragDataFrom）。
	card.Drag(pathDrag{hostID: a.viewID, path: pv.path}).DragDataFrom(func() transfer.Data {
		s.previewDragging = true
		return androidPreviewDragData(pv)
	}, transfer.DragOptions{
		Done: func(transfer.Result) {
			s.previewDragging = false
			if s.invalidate != nil {
				s.invalidate()
			}
		},
	})
	card.Children(func() {
		if pv.thumb != nil {
			thumbBox := ui.Box(c.Key("preview-open")).Size(sz(44), sz(56)).Radius(rSmall).Background(p.canvas).Center().
				Role(ui.RoleButton).Label(m.AndroidPreviewOpen()).Tooltip(m.AndroidPreviewOpen())
			thumbBox.Children(func() {
				ui.Image(c, pv.thumb).Fill().Fit(ui.Contain)
			})
			if thumbBox.Clicked() {
				go func(target string) { _ = exec.Command("open", "--", target).Run() }(pv.path)
			}
		}
		ui.Column(c).Gap(4).MaxWidth(sz(180)).Children(func() {
			title := m.AndroidStatusScreenshot()
			if pv.isVideo {
				title = m.AndroidStatusRecorded()
			}
			ui.Text(c, title).FontSize(fsSmall).FontWeight(fwMedium).MaxLines(1)
			ui.Text(c, pv.name).FontSize(fsSmall).TextColor(t.TextMuted).MaxLines(1)
			ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
				if !pv.isVideo && len(pv.pngBytes) > 0 {
					if iconButtonSized(c.Key("preview-copy"), iconPaste, m.CommonCopy(), compactBox(), smallIcon()).Clicked() {
						if err := mygo.Clipboard.Write(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, pv.pngBytes)))); err != nil {
							a.err = errtext.Text(err)
						} else {
							s.setStatus(m.AndroidStatusCopiedImage())
						}
					}
				}
				if iconButtonSized(c.Key("preview-reveal"), iconFolder, m.AndroidPreviewReveal(), compactBox(), smallIcon()).Clicked() {
					go func(target string) { _ = exec.Command("open", "-R", "--", target).Run() }(pv.path)
				}
				if iconButtonSized(c.Key("preview-close"), iconClose, m.CommonClose(), compactBox(), smallIcon()).Clicked() {
					s.preview = nil
				}
			})
		})
	})
	if s.preview == nil {
		return
	}
	now := c.Now()
	if !card.Hovered() && !card.Dragging() && !s.previewDragging {
		if !pv.lastTick.IsZero() && now.After(pv.lastTick) {
			pv.remaining -= now.Sub(pv.lastTick)
		}
		if pv.remaining <= 0 {
			s.preview = nil
			return
		}
		c.After(min(pv.remaining, 250*time.Millisecond))
	}
	pv.lastTick = now
}

func encodePNGBytes(img *image.RGBA) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
