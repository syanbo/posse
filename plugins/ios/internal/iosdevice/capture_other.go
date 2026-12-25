//go:build !darwin

package iosdevice

import (
	"context"
	"sync"
	"sync/atomic"
)

type CaptureSession struct {
	audioAllowed  bool
	sessionMu     sync.Mutex
	audioMu       sync.Mutex
	audioReader   *captureAudioReader
	audioAccessFn func(context.Context) error
	audioAttachFn func() error
	audioDetachFn func()
	closed        atomic.Bool
	closeOnce     sync.Once
}

func OpenCapture(_ context.Context, _ CaptureOptions) (*CaptureSession, error) {
	return nil, errCaptureUnavailable
}

func (c *CaptureSession) Close() error {
	if c == nil {
		return nil
	}
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		c.audioMu.Lock()
		reader := c.audioReader
		c.audioReader = nil
		c.audioMu.Unlock()
		if reader != nil {
			_ = reader.Close()
		}
		c.sessionMu.Lock()
		if c.audioDetachFn != nil && reader != nil {
			c.audioDetachFn()
		}
		c.sessionMu.Unlock()
	})
	return nil
}

func (c *CaptureSession) HasAudio() bool { return c != nil && c.audioAllowed && !c.closed.Load() }

func (c *CaptureSession) ensureAudioAccess(ctx context.Context) error {
	if c.audioAccessFn != nil {
		return c.audioAccessFn(ctx)
	}
	return errCaptureUnavailable
}

func (c *CaptureSession) attachAudioLocked() error {
	if c.audioAttachFn != nil {
		return c.audioAttachFn()
	}
	return errCaptureUnavailable
}

func (c *CaptureSession) detachAudioLocked() {
	if c.audioDetachFn != nil {
		c.audioDetachFn()
	}
}
