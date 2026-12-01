//go:build !darwin

package app

func androidMacClipboardRevision() int64 { return -1 }

func androidMacClipboardImage() ([]byte, error) { return nil, nil }
