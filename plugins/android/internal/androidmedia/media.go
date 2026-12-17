package androidmedia

import (
	"context"

	"posse/internal/devicemedia"
	"posse/plugins/android/internal/androidmirror"
)

// Media 是 Android 投屏音频与本地录屏控制器的薄包装，底层复用 internal/devicemedia。
type Media = devicemedia.Media

type androidAudioStream struct {
	s *androidmirror.Session
}

func (a *androidAudioStream) NextAudio() (devicemedia.AudioPacket, error) {
	p, err := a.s.NextAudio()
	if err != nil {
		return devicemedia.AudioPacket{}, err
	}
	return devicemedia.AudioPacket{Data: p.Data, PTS: p.PTS}, nil
}

func (a *androidAudioStream) Close() error { a.s.Close(); return nil }

// New 为指定 Android 设备创建音视频回放与录屏控制器。
func New(ctx context.Context, client androidmirror.Client, serial string) *Media {
	return devicemedia.New(ctx, func(openCtx context.Context) (devicemedia.AudioStream, error) {
		s, err := client.OpenAudio(openCtx, serial)
		if err != nil {
			return nil, err
		}
		return &androidAudioStream{s: s}, nil
	})
}
