//go:build !darwin

package iosdevice

import (
	"context"
	"sync"
	"sync/atomic"
)

type CaptureSession struct {
	audioMu     sync.Mutex
	audioReader *captureAudioReader
	closed      atomic.Bool
}

func OpenCapture(_ context.Context, _ CaptureOptions) (*CaptureSession, error) {
	return nil, errCaptureUnavailable
}

func (c *CaptureSession) Close() error { return nil }

func (c *CaptureSession) HasAudio() bool { return false }
