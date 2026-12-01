//go:build !darwin

package androidvideo

import "image"

type Decoder struct{}

func NewDecoder() (*Decoder, error)                 { return nil, errUnavailable }
func (*Decoder) Decode([]byte) (*image.RGBA, error) { return nil, errUnavailable }
func (*Decoder) Close()                             {}
