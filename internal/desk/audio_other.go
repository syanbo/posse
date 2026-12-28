//go:build !darwin

package desk

import "errors"

type OpusEncoder struct{}

func NewOpusEncoder() (*OpusEncoder, error)             { return nil, errors.New("desk: audio unsupported") }
func (*OpusEncoder) PushInterleaved([]float32) [][]byte { return nil }
func (*OpusEncoder) PushSampleBuffer(uintptr) [][]byte  { return nil }
func (*OpusEncoder) NextSeq() uint16                    { return 0 }
func (*OpusEncoder) Reset()                             {}
func (*OpusEncoder) Close()                             {}
