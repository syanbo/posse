package app

import (
	"image"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"posse/internal/androidmedia"
	"posse/internal/errtext"
)

func (a *app) androidMediaStatus(s *androidMirrorStream) (bool, bool) {
	if m := s.media.Load(); m != nil {
		return m.Status()
	}
	return false, false
}
func (a *app) runAndroidMedia(s *androidMirrorStream, fn func(*androidmedia.Media) error) {
	if !a.isAndroidStreamActive(s) || !s.request.current() || s.mediaBusy {
		return
	}
	m := s.media.Load()
	if m == nil {
		return
	}
	s.mediaBusy = true
	go func() {
		err := fn(m)
		a.updateAndroid(s, func() {
			s.mediaBusy = false
			if err != nil && a.isAndroidStreamActive(s) {
				a.err = errtext.Text(err)
			}
		})
	}()
}
func (a *app) toggleAndroidPlayback(s *androidMirrorStream) {
	on, _ := a.androidMediaStatus(s)
	a.runAndroidMedia(s, func(m *androidmedia.Media) error { return m.SetPlayback(!on) })
}
func (a *app) toggleAndroidRecording(s *androidMirrorStream) {
	if !a.isAndroidStreamActive(s) || !s.request.current() || s.mediaBusy {
		return
	}
	_, recording := a.androidMediaStatus(s)
	if recording {
		savedPath := s.recordPath
		savedThumb := s.recordThumb
		a.runAndroidMedia(s, func(m *androidmedia.Media) error {
			err := m.StopRecording()
			if err == nil {
				a.updateAndroid(s, func() {
					if a.isAndroidStreamActive(s) {
						s.recordStart = time.Time{}
						s.recordPath = ""
						s.recordThumb = nil
						s.setStatus(appL().AndroidStatusRecorded())
						a.showAndroidSavedPreview(s, savedPath, savedThumb, nil, true)
					}
				})
			}
			return err
		})
		return
	}
	title := appL().AndroidRecordingSave()
	defaultPath := filepath.Join(androidScreenshotDir(), "Android-"+time.Now().Format("20060102-150405")+".mov")
	parent := s.hostWindow(a)
	a.inDialog(func() []string {
		path, err := saveDialog(mygo.SaveDialogOptions{Parent: parent, Title: title, DefaultPath: defaultPath, CreateDirectories: true, Filters: []mygo.FileFilter{{Name: "QuickTime", Extensions: []string{"mov"}}}})
		if err != nil {
			a.update(func() { a.err = errtext.Text(err) })
			return nil
		}
		if path == "" {
			return nil
		}
		return []string{path}
	}, func(paths []string) {
		if len(paths) != 1 {
			return
		}
		path := paths[0]
		if !strings.EqualFold(filepath.Ext(path), ".mov") {
			a.err = appL().AndroidRecordingExtension()
			return
		}
		var thumb *image.RGBA
		if s.displayedFrame != nil {
			thumb = s.displayedFrame.image
		}
		a.runAndroidMedia(s, func(m *androidmedia.Media) error {
			err := m.StartRecording(path)
			if err == nil {
				a.updateAndroid(s, func() {
					if a.isAndroidStreamActive(s) {
						s.recordStart = time.Now()
						s.recordPath = path
						s.recordThumb = thumb
					}
				})
			}
			return err
		})
	})
}
