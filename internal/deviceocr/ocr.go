package deviceocr

import (
	"errors"
	"image"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"posse/internal/deviceui"
)

var ErrUnavailable = errors.New("local Vision OCR is unavailable on this platform")

// Box 表示识别到的一段文字及其在原图中的像素矩形（左上角原点）。
type Box struct {
	Text       string          `json:"text"`
	Confidence float32         `json:"confidence"`
	Bounds     image.Rectangle `json:"bounds"`
}

// Options 控制本地 Vision OCR 的精度与识别语言。
type Options struct {
	Accurate  bool
	Languages []string
}

// visionBoxToRect 将 Vision 左下角原点归一化矩形转换为像素左上角矩形。
func visionBoxToRect(x, y, w, h float64, imgW, imgH int) image.Rectangle {
	if imgW <= 0 || imgH <= 0 || w <= 0 || h <= 0 {
		return image.Rectangle{}
	}
	left := int(math.Round(x * float64(imgW)))
	right := int(math.Round((x + w) * float64(imgW)))
	top := int(math.Round((1.0 - y - h) * float64(imgH)))
	bottom := int(math.Round((1.0 - y) * float64(imgH)))
	return image.Rect(left, top, right, bottom).Intersect(image.Rect(0, 0, imgW, imgH))
}

// utf16SubstringRanges 在原文中大小写不敏感地定位所有匹配子串的 UTF-16 偏移与长度（供 Vision boundingBoxForRange 使用）。
func utf16SubstringRanges(text, query string) [][2]uint64 {
	q := strings.TrimSpace(query)
	if text == "" || q == "" {
		return nil
	}
	origRunes := []rune(text)
	lowRunes := make([]rune, len(origRunes))
	for i, r := range origRunes {
		lowRunes[i] = unicode.ToLower(r)
	}
	qOrig := []rune(q)
	qRunes := make([]rune, len(qOrig))
	for i, r := range qOrig {
		qRunes[i] = unicode.ToLower(r)
	}
	if len(qRunes) == 0 || len(qRunes) > len(lowRunes) {
		return nil
	}
	// 预计算每个 rune 对应的 UTF-16 偏移表。
	utf16Off := make([]uint64, len(origRunes)+1)
	for i, r := range origRunes {
		utf16Off[i+1] = utf16Off[i] + uint64(utf16.RuneLen(r))
	}
	var out [][2]uint64
	for i := 0; i <= len(lowRunes)-len(qRunes); i++ {
		matched := true
		for j := range qRunes {
			if lowRunes[i+j] != qRunes[j] {
				matched = false
				break
			}
		}
		if matched {
			loc := utf16Off[i]
			ln := utf16Off[i+len(qRunes)] - loc
			if ln > 0 {
				out = append(out, [2]uint64{loc, ln})
			}
			i += len(qRunes) - 1
		}
	}
	return out
}

// proportionalSubRect 当 Vision 未返回精确子串框时，按 UTF-16 字符比例切分行矩形作为兜底定位。
func proportionalSubRect(lineRect image.Rectangle, loc, length, totalUTF16 uint64) image.Rectangle {
	if lineRect.Empty() || totalUTF16 == 0 || length == 0 {
		return lineRect
	}
	w := float64(lineRect.Dx())
	x1 := lineRect.Min.X + int(math.Round(w*float64(loc)/float64(totalUTF16)))
	x2 := lineRect.Min.X + int(math.Round(w*float64(loc+length)/float64(totalUTF16)))
	if x2 <= x1 {
		x2 = x1 + 1
	}
	return image.Rect(x1, lineRect.Min.Y, x2, lineRect.Max.Y).Intersect(lineRect)
}

// ScaleBoxes 将 OCR 识别框从源帧尺寸映射到目标物理屏幕尺寸，保证与物理像素坐标空间一致。
func ScaleBoxes(boxes []Box, srcW, srcH, dstW, dstH int) []Box {
	if len(boxes) == 0 || srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0 || (srcW == dstW && srcH == dstH) {
		return boxes
	}
	sx := float64(dstW) / float64(srcW)
	sy := float64(dstH) / float64(srcH)
	bounds := image.Rect(0, 0, dstW, dstH)
	out := make([]Box, len(boxes))
	for i, b := range boxes {
		out[i] = Box{
			Text:       b.Text,
			Confidence: b.Confidence,
			Bounds: image.Rect(
				int(math.Round(float64(b.Bounds.Min.X)*sx)),
				int(math.Round(float64(b.Bounds.Min.Y)*sy)),
				int(math.Round(float64(b.Bounds.Max.X)*sx)),
				int(math.Round(float64(b.Bounds.Max.Y)*sy)),
			).Intersect(bounds),
		}
	}
	return out
}

// ToObservation 将 OCR 文字块转换为统一的 deviceui.Observation 模型，便于复用 Filter/Wait/Annotate。
func ToObservation(boxes []Box, width, height int, source string) *deviceui.Observation {
	if source == "" {
		source = "vision-ocr"
	}
	nodes := make([]deviceui.Node, 0, len(boxes))
	for _, b := range boxes {
		text := strings.TrimSpace(b.Text)
		if text == "" || b.Bounds.Empty() {
			continue
		}
		nodes = append(nodes, deviceui.Node{
			Type:   "text",
			Text:   text,
			Bounds: deviceui.Rect{Left: b.Bounds.Min.X, Top: b.Bounds.Min.Y, Right: b.Bounds.Max.X, Bottom: b.Bounds.Max.Y},
			Traits: []string{"ocr"},
		})
	}
	for i := range nodes {
		nodes[i].Ref = "e" + itoa(i+1)
	}
	return &deviceui.Observation{
		CapturedAt: time.Now(),
		Source:     source,
		Width:      width,
		Height:     height,
		Nodes:      nodes,
		AllNodes:   nodes,
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
