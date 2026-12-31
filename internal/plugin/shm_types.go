package plugin

import (
	"image"
)

// FrameFormat 描述共享内存帧环中的像素布局。
type FrameFormat uint8

const (
	FrameFormatRGBA FrameFormat = 0
	FrameFormatNV12 FrameFormat = 1
)

// YUVMatrix 描述 NV12 像素的 Y'CbCr 转 RGB 色彩矩阵，取值与 mygo ui.YUVMatrix 对齐。
type YUVMatrix uint8

const (
	YUVMatrixBT601  YUVMatrix = 0
	YUVMatrixBT709  YUVMatrix = 1
	YUVMatrixBT2020 YUVMatrix = 2
)

// FrameMeta 描述从 SHM 拷贝出的最新一帧元数据。
type FrameMeta struct {
	Seq         uint64
	Width       int
	Height      int
	Orientation int
	Format      FrameFormat
	Matrix      YUVMatrix
	FullRange   bool
	TimestampNs int64
}

// NV12Frame 保存按紧致规范布局存储在 Go 堆上的双平面 NV12 图像：
// Y 平面位于 Data[:YStride*Height]（YStride == Width），
// UV 平面紧随其后位于 Data[YStride*Height:]（UVStride == 2*((Width+1)/2)，恒为偶数以匹配 mygo 断言）。
type NV12Frame struct {
	Width     int
	Height    int
	YStride   int
	UVStride  int
	Matrix    YUVMatrix
	FullRange bool
	Data      []byte
}

// NV12Layout 计算紧致 NV12 的平面步长与总字节数。
func NV12Layout(width, height int) (yStride, uvStride, yBytes, uvBytes, total int) {
	yStride = width
	cw := (width + 1) / 2
	ch := (height + 1) / 2
	uvStride = 2 * cw
	yBytes = yStride * height
	uvBytes = uvStride * ch
	total = yBytes + uvBytes
	return
}

// YPlane 返回 Y 亮度平面切片。
func (f *NV12Frame) YPlane() []byte {
	if f == nil || f.Width <= 0 || f.Height <= 0 {
		return nil
	}
	n := f.YStride * f.Height
	if n <= 0 || len(f.Data) < n {
		return nil
	}
	return f.Data[:n]
}

// UVPlane 返回交错 CbCr 色度平面切片。
func (f *NV12Frame) UVPlane() []byte {
	if f == nil || f.Width <= 0 || f.Height <= 0 {
		return nil
	}
	yBytes := f.YStride * f.Height
	ch := (f.Height + 1) / 2
	uvBytes := f.UVStride * ch
	if yBytes < 0 || uvBytes <= 0 || len(f.Data) < yBytes+uvBytes {
		return nil
	}
	return f.Data[yBytes : yBytes+uvBytes]
}

// CapBytes 返回底层切片已分配容量，供宿主与插件内存遥测统计。
func (f *NV12Frame) CapBytes() uint64 {
	if f == nil {
		return 0
	}
	return uint64(cap(f.Data))
}

// ToRGBA 将紧致 NV12 帧按色彩矩阵与量程转换为 *image.RGBA（用于静态预览缩略图与非热路径回退）。
func (f *NV12Frame) ToRGBA(dst *image.RGBA) *image.RGBA {
	if f == nil || f.Width <= 0 || f.Height <= 0 {
		return dst
	}
	yPlane := f.YPlane()
	uvPlane := f.UVPlane()
	if yPlane == nil || uvPlane == nil {
		return dst
	}
	w, h := f.Width, f.Height
	if dst == nil || dst.Bounds().Dx() != w || dst.Bounds().Dy() != h || dst.Stride != w*4 {
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	var kr, kb float32
	switch f.Matrix {
	case YUVMatrixBT601:
		kr, kb = 0.299, 0.114
	case YUVMatrixBT2020:
		kr, kb = 0.2627, 0.0593
	default:
		kr, kb = 0.2126, 0.0722
	}
	kg := 1 - kr - kb
	rCr := 2 * (1 - kr)
	bCb := 2 * (1 - kb)
	gCr := rCr * kr / kg
	gCb := bCb * kb / kg

	pix := dst.Pix
	full := f.FullRange
	for y := 0; y < h; y++ {
		yRow := yPlane[y*f.YStride:]
		uvRow := uvPlane[(y/2)*f.UVStride:]
		dstRow := pix[y*dst.Stride:]
		for x := 0; x < w; x++ {
			yv := float32(yRow[x])
			uvOff := (x / 2) * 2
			cb := float32(uvRow[uvOff]) - 128
			cr := float32(uvRow[uvOff+1]) - 128
			if !full {
				yv = (yv - 16) * (255.0 / 219.0)
				cb *= 255.0 / 224.0
				cr *= 255.0 / 224.0
			}
			r := yv + rCr*cr
			g := yv - gCr*cr - gCb*cb
			b := yv + bCb*cb
			off := x * 4
			dstRow[off] = clampU8(r)
			dstRow[off+1] = clampU8(g)
			dstRow[off+2] = clampU8(b)
			dstRow[off+3] = 255
		}
	}
	return dst
}

func clampU8(v float32) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}

// packSlotOrientation 在保持 shmVersion=1 与 32 字节 shmSlotMeta 不变的前提下，
// 将像素格式与色彩信息打包到 orientation 高 16 位（旧 RGBA 写者高位为 0，完全向后兼容）。
func packSlotOrientation(orientation int, format FrameFormat, matrix YUVMatrix, fullRange bool) uint32 {
	v := uint32(orientation&0xFFFF) | (uint32(format) << 16) | (uint32(matrix&0x0F) << 24)
	if fullRange {
		v |= 1 << 28
	}
	return v
}

func unpackSlotOrientation(packed uint32) (orientation int, format FrameFormat, matrix YUVMatrix, fullRange bool) {
	orientation = int(packed & 0xFFFF)
	format = FrameFormat((packed >> 16) & 0xFF)
	matrix = YUVMatrix((packed >> 24) & 0x0F)
	fullRange = (packed & (1 << 28)) != 0
	return
}
