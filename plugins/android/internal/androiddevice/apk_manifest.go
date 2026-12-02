package androiddevice

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type apkIdentity struct{ Package, Split, Version string }

var errAPKManifest = errors.New("invalid Android APK manifest")

const androidManifestNS = "http://schemas.android.com/apk/res/android"
const maxManifest = 16 << 20

var apkIdentifier = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*(\.[a-zA-Z][a-zA-Z0-9_]*)*$`)

func readAPKIdentity(file string) (apkIdentity, error) {
	z, err := zip.OpenReader(file)
	if err != nil {
		return apkIdentity{}, errAPKManifest
	}
	defer z.Close()
	var manifest *zip.File
	for _, entry := range z.File {
		if entry.Name == "AndroidManifest.xml" {
			if manifest != nil {
				return apkIdentity{}, errAPKManifest
			}
			manifest = entry
		}
	}
	if manifest == nil || manifest.UncompressedSize64 > maxManifest {
		return apkIdentity{}, errAPKManifest
	}
	r, err := manifest.Open()
	if err != nil {
		return apkIdentity{}, errAPKManifest
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, maxManifest+1))
	if err != nil || len(data) > maxManifest {
		return apkIdentity{}, errAPKManifest
	}
	return manifestIdentity(data)
}

func manifestIdentity(data []byte) (apkIdentity, error) {
	var attrs []xml.Attr
	if len(data) >= 8 && binary.LittleEndian.Uint16(data) == 3 {
		var ok bool
		attrs, ok = axmlRoot(data)
		if !ok {
			return apkIdentity{}, errAPKManifest
		}
	} else {
		d := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})))
		for {
			t, err := d.Token()
			if err != nil {
				return apkIdentity{}, errAPKManifest
			}
			if el, ok := t.(xml.StartElement); ok {
				if el.Name != (xml.Name{Local: "manifest"}) {
					return apkIdentity{}, errAPKManifest
				}
				attrs = el.Attr
				break
			}
		}
	}
	var id apkIdentity
	seen := make(map[xml.Name]bool, 4)
	var low, high uint64
	for _, a := range attrs {
		switch a.Name {
		case xml.Name{Local: "package"}:
			id.Package = a.Value
		case xml.Name{Local: "split"}:
			id.Split = a.Value
		case xml.Name{Space: androidManifestNS, Local: "versionCode"}, xml.Name{Space: androidManifestNS, Local: "versionCodeMajor"}:
			value, base := a.Value, 10
			if strings.HasPrefix(value, "0x") || strings.HasPrefix(value, "0X") {
				value, base = value[2:], 16
			}
			v, err := strconv.ParseUint(value, base, 32)
			if err != nil {
				return apkIdentity{}, errAPKManifest
			}
			if a.Name.Local == "versionCode" {
				low = v
			} else {
				high = v
			}
		default:
			continue
		}
		if seen[a.Name] {
			return apkIdentity{}, errAPKManifest
		}
		seen[a.Name] = true
	}
	if len(id.Package) > 255 || id.Package != "android" && !strings.ContainsRune(id.Package, '.') || !apkIdentifier.MatchString(id.Package) || id.Split != "" && !apkIdentifier.MatchString(id.Split) {
		return apkIdentity{}, errAPKManifest
	}
	id.Version = strconv.FormatUint(high<<32|low, 10)
	return id, nil
}

var axmlOrder = binary.LittleEndian

// Android ResourceTypes.h 的 ResChunk_header 让后续字段都能在本块的实际范围内读取。
func axmlChunk(b []byte) (header, size int, ok bool) {
	if len(b) < 8 {
		return
	}
	header, size = int(axmlOrder.Uint16(b[2:])), int(axmlOrder.Uint32(b[4:]))
	return header, size, header >= 8 && header <= size && size <= len(b)
}

type axmlPool struct {
	offsets, text []byte
	utf8          bool
}

func axmlStrings(b []byte, header int) (axmlPool, bool) {
	if header < 28 {
		return axmlPool{}, false
	}
	count, styles := int(axmlOrder.Uint32(b[8:])), int(axmlOrder.Uint32(b[12:]))
	start, end := int(axmlOrder.Uint32(b[20:])), int(axmlOrder.Uint32(b[24:]))
	if end == 0 {
		end = len(b)
	}
	if start < header || start > end || end > len(b) || count+styles > (start-header)/4 {
		return axmlPool{}, false
	}
	return axmlPool{b[header : header+count*4], b[start:end], axmlOrder.Uint32(b[16:])&0x100 != 0}, true
}

func axmlLength(b []byte, wide bool) (int, int, bool) {
	if wide {
		if len(b) < 2 {
			return 0, 0, false
		}
		v := int(axmlOrder.Uint16(b))
		if v < 0x8000 {
			return v, 2, true
		}
		if len(b) < 4 {
			return 0, 0, false
		}
		return (v&0x7fff)<<16 | int(axmlOrder.Uint16(b[2:])), 4, true
	}
	if len(b) == 0 {
		return 0, 0, false
	}
	v := int(b[0])
	if v < 0x80 {
		return v, 1, true
	}
	if len(b) < 2 {
		return 0, 0, false
	}
	return (v&0x7f)<<8 | int(b[1]), 2, true
}

func (p axmlPool) get(index uint32) (string, bool) {
	if index >= uint32(len(p.offsets)/4) {
		return "", false
	}
	start := int(axmlOrder.Uint32(p.offsets[4*index:]))
	if start >= len(p.text) {
		return "", false
	}
	b := p.text[start:]
	n, k, ok := axmlLength(b, !p.utf8)
	if !ok {
		return "", false
	}
	b = b[k:]
	// 这里只读取标签、包名和属性名，避免为无关资源字符串分配大块内存。
	if n > 4096 {
		return "", false
	}
	if p.utf8 {
		n, k, ok = axmlLength(b, false)
		if !ok || n >= len(b)-k || b[k+n] != 0 || !utf8.Valid(b[k:k+n]) {
			return "", false
		}
		return string(b[k : k+n]), true
	}
	if n > (len(b)-2)/2 || len(b) < 2 || axmlOrder.Uint16(b[2*n:]) != 0 {
		return "", false
	}
	u := make([]uint16, n)
	for i := range u {
		u[i] = axmlOrder.Uint16(b[2*i:])
	}
	return string(utf16.Decode(u)), true
}

func axmlRoot(data []byte) ([]xml.Attr, bool) {
	header, size, ok := axmlChunk(data)
	if !ok || size != len(data) {
		return nil, false
	}
	var pool axmlPool
	for pos := header; pos < size; {
		part := data[pos:]
		h, n, ok := axmlChunk(part)
		if !ok {
			return nil, false
		}
		part = part[:n]
		switch axmlOrder.Uint16(part) {
		case 1:
			if pool.offsets != nil {
				return nil, false
			}
			pool, ok = axmlStrings(part, h)
			if !ok {
				return nil, false
			}
		case 0x0102:
			if h < 16 {
				return nil, false
			}
			return pool.rootAttributes(part[h:])
		}
		pos += n
	}
	return nil, false
}

func (p axmlPool) rootAttributes(ext []byte) ([]xml.Attr, bool) {
	const noString = 0xffffffff
	if len(ext) < 20 || axmlOrder.Uint32(ext) != noString {
		return nil, false
	}
	name, ok := p.get(axmlOrder.Uint32(ext[4:]))
	if !ok || name != "manifest" {
		return nil, false
	}
	start, step, count := int(axmlOrder.Uint16(ext[8:])), int(axmlOrder.Uint16(ext[10:])), int(axmlOrder.Uint16(ext[12:]))
	if start < 20 || step < 20 || start > len(ext) || count > (len(ext)-start)/step || count > 1024 {
		return nil, false
	}
	var out []xml.Attr
	for i := range count {
		a := ext[start+i*step:]
		key, ok := p.get(axmlOrder.Uint32(a[4:]))
		if !ok {
			return nil, false
		}
		var ns string
		if ref := axmlOrder.Uint32(a); ref != noString {
			ns, ok = p.get(ref)
			if !ok {
				return nil, false
			}
		}
		text := ns == "" && (key == "package" || key == "split")
		number := ns == androidManifestNS && (key == "versionCode" || key == "versionCodeMajor")
		if !text && !number {
			continue
		}
		if axmlOrder.Uint16(a[12:]) < 8 {
			return nil, false
		}
		val := ""
		payload := axmlOrder.Uint32(a[16:])
		switch {
		case a[15] == 3:
			val, ok = p.get(payload)
		case number && (a[15] == 0x10 || a[15] == 0x11):
			val = strconv.FormatUint(uint64(payload), 10)
		default:
			return nil, false
		}
		if !ok {
			return nil, false
		}
		out = append(out, xml.Attr{Name: xml.Name{Space: ns, Local: key}, Value: val})
	}
	return out, true
}
