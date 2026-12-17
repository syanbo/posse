//go:build !darwin

package deskclient

import (
	"errors"

	"posse/internal/desk"
)

type AudioPlayer struct{}

func NewAudioPlayer() (*AudioPlayer, error)      { return nil, errors.New("deskclient: audio unsupported") }
func (*AudioPlayer) FeedPacket(desk.AudioPacket) {}
func (*AudioPlayer) SetMuted(bool)               {}
func (*AudioPlayer) Muted() bool                 { return true }
func (*AudioPlayer) Close()                      {}
