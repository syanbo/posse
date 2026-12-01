package androiddevice

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image/png"
	"strconv"
	"strings"
	"time"
)

const MaxClipboardImage = 20 << 20

// 不为手机侧的粘贴操作解压整张图。连同 CRC 和末尾一起核对，避免残缺的图片覆盖原剪贴板。
func clipboardPNG(data []byte) bool {
	if _, err := png.DecodeConfig(bytes.NewReader(data)); err != nil {
		return false
	}
	havePixels := false
	for pos := 8; len(data)-pos >= 12; {
		size := binary.BigEndian.Uint32(data[pos:])
		if size > uint32(len(data)-pos-12) {
			return false
		}
		end := pos + 8 + int(size)
		if binary.BigEndian.Uint32(data[end:]) != crc32.ChecksumIEEE(data[pos+4:end]) {
			return false
		}
		switch string(data[pos+4 : pos+8]) {
		case "IDAT":
			havePixels = havePixels || size > 0
		case "IEND":
			return havePixels && size == 0 && end+4 == len(data)
		}
		pos = end + 4
	}
	return false
}

func (d Device) SetClipboardImage(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(data) > MaxClipboardImage {
		return errors.New("Android clipboard images must be 20 MiB or smaller")
	}
	if !clipboardPNG(data) {
		return errors.New("invalid PNG image")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := d.runHelper(ctx, "ClipboardImage", data, strconv.Itoa(len(data)))
	if err != nil {
		return err
	}
	switch strings.TrimSpace(string(out)) {
	case "ok":
		return nil
	case "permission":
		return errors.New("Android denied image clipboard or media access")
	case "storage":
		return errors.New("Android could not store the clipboard image")
	case "unconfirmed":
		return errors.New("Android could not confirm the image clipboard")
	default:
		return errors.New("Android image clipboard is unavailable on this device or user profile")
	}
}
