package androiddevice

import (
	"encoding/binary"
	"errors"
	"io/fs"
	"path"
	"strings"
	"unicode/utf8"
)

var (
	errInvalidBundle      = errors.New("invalid Android package archive")
	errUnsupportedBundle  = errors.New("unsupported Android bundle targeting")
	errIncompatibleBundle = errors.New("no compatible APKs for this Android device")
)

type bundleDeviceSpec struct {
	SDK     int      `json:"sdkVersion"`
	Density int      `json:"screenDensity"`
	ABIs    []string `json:"supportedAbis"`
	Locales []string `json:"supportedLocales"`
}

type bundleField struct {
	num, wire int
	data      []byte
	value     uint64
}

// 只切出一层 protobuf，不递归展开未知字段。长度和字段数都受限。
func readBundleFields(raw []byte) ([]bundleField, error) {
	var fields []bundleField
	for len(raw) > 0 {
		if len(fields) > maxArchiveMembers*4 {
			return nil, errInvalidBundle
		}
		tag, n := binary.Uvarint(raw)
		if n <= 0 || tag>>3 == 0 || tag>>3 > 0x1fffffff {
			return nil, errInvalidBundle
		}
		raw = raw[n:]
		f := bundleField{num: int(tag >> 3), wire: int(tag & 7)}
		switch f.wire {
		case 0:
			f.value, n = binary.Uvarint(raw)
			if n <= 0 {
				return nil, errInvalidBundle
			}
			raw = raw[n:]
		case 2:
			size, n := binary.Uvarint(raw)
			if n <= 0 || size > uint64(len(raw)-n) {
				return nil, errInvalidBundle
			}
			f.data, raw = raw[n:n+int(size)], raw[n+int(size):]
		case 1, 5:
			n = 4
			if f.wire == 1 {
				n = 8
			}
			if len(raw) < n {
				return nil, errInvalidBundle
			}
			f.data, raw = raw[:n], raw[n:]
		default:
			return nil, errInvalidBundle
		}
		fields = append(fields, f)
	}
	return fields, nil
}

type bundleRecord map[int][]bundleField
type bundleKind int

const (
	bundleNumber bundleKind = iota
	bundleBytes
	bundleRepeated
)

func parseBundleRecord(raw []byte, schema map[int]bundleKind) (bundleRecord, error) {
	fields, err := readBundleFields(raw)
	if err != nil {
		return nil, err
	}
	r := bundleRecord{}
	for _, f := range fields {
		kind, ok := schema[f.num]
		if !ok {
			return nil, errUnsupportedBundle
		}
		want := 2
		if kind == bundleNumber {
			want = 0
		}
		if f.wire != want || kind != bundleRepeated && len(r[f.num]) != 0 {
			return nil, errInvalidBundle
		}
		r[f.num] = append(r[f.num], f)
	}
	return r, nil
}
func (r bundleRecord) one(n int) bundleField {
	if f := r[n]; len(f) > 0 {
		return f[0]
	}
	return bundleField{}
}

// 字段号来自 google/bundletool 的 commands.proto。只忽略不参与投放的已知元数据。
var (
	tocSchema         = map[int]bundleKind{1: bundleRepeated, 2: bundleBytes, 4: bundleBytes, 5: bundleBytes, 8: bundleRepeated}
	variantSchema     = map[int]bundleKind{1: bundleBytes, 2: bundleRepeated, 3: bundleNumber, 4: bundleBytes}
	apkSetSchema      = map[int]bundleKind{1: bundleBytes, 2: bundleRepeated}
	moduleSchema      = map[int]bundleKind{1: bundleBytes, 2: bundleNumber, 3: bundleNumber, 4: bundleRepeated, 5: bundleBytes, 6: bundleNumber, 7: bundleNumber}
	descriptionSchema = map[int]bundleKind{1: bundleBytes, 2: bundleBytes, 3: bundleBytes, 4: bundleBytes, 5: bundleBytes, 10: bundleBytes}
)

func bundleAPKPaths(raw []byte, spec bundleDeviceSpec) ([]string, error) {
	toc, err := parseBundleRecord(raw, tocSchema)
	if err != nil {
		return nil, err
	}
	if len(toc[1]) == 0 {
		return nil, errInvalidBundle
	}
	if p := toc.one(5).data; len(p) != 0 {
		local, e := parseBundleRecord(p, map[int]bundleKind{1: bundleNumber, 2: bundleBytes})
		if e != nil {
			return nil, e
		}
		if local.one(1).value != 0 {
			return nil, errUnsupportedBundle
		}
	}
	var selected []string
	for _, item := range toc[1] {
		v, e := parseBundleRecord(item.data, variantSchema)
		if e != nil {
			return nil, e
		}
		ok, e := matchesBundleTarget(v.one(1).data, true, spec)
		if errors.Is(e, errIncompatibleBundle) {
			continue
		}
		if e != nil {
			return nil, e
		}
		if !ok {
			continue
		}
		paths, e := variantAPKPaths(v, spec)
		if e != nil {
			return nil, e
		}
		// 纯 instant variant 不参与常规安装；不同 variant 的 APK 不得混装。
		if len(paths) == 0 {
			continue
		}
		if selected != nil {
			return nil, errUnsupportedBundle
		}
		selected = paths
	}
	if len(selected) == 0 {
		return nil, errIncompatibleBundle
	}
	return selected, nil
}

func variantAPKPaths(v bundleRecord, spec bundleDeviceSpec) ([]string, error) {
	var paths []string
	seen := map[string]bool{}
	modules := map[string]bool{}
	var deps []string
	standalone, splitKind, normal, instant := false, false, false, false
	for _, set := range v[2] {
		apkSet, err := parseBundleRecord(set.data, apkSetSchema)
		if err != nil {
			return nil, err
		}
		meta, err := parseBundleRecord(apkSet.one(1).data, moduleSchema)
		if err != nil {
			return nil, err
		}
		name := string(meta.one(1).data)
		if name == "" || !utf8.ValidString(name) || len(apkSet[2]) == 0 {
			return nil, errInvalidBundle
		}
		if len(meta.one(5).data) != 0 || meta.one(7).value > 1 || meta.one(6).value > 2 {
			return nil, errUnsupportedBundle
		}
		if meta.one(6).value == 2 || meta.one(2).value == 1 {
			continue
		}
		if modules[name] {
			return nil, errInvalidBundle
		}
		modules[name] = true
		for _, dep := range meta[4] {
			deps = append(deps, string(dep.data))
		}
		masters := 0
		var requiredDims, matchedDims uint8
		for _, entry := range apkSet[2] {
			desc, e := parseBundleRecord(entry.data, descriptionSchema)
			if e != nil {
				return nil, e
			}
			file := string(desc.one(2).data)
			if !fs.ValidPath(file) || strings.ContainsAny(file, "\\:\x00") || !strings.EqualFold(path.Ext(file), ".apk") {
				return nil, errInvalidBundle
			}
			if len(desc[3])+len(desc[4])+len(desc[5]) != 1 {
				return nil, errInvalidBundle
			}
			if len(desc[5]) != 0 {
				instant = true
				continue
			}
			normal = true
			standalone = standalone || len(desc[4]) != 0
			splitKind = splitKind || len(desc[3]) != 0
			if standalone && splitKind {
				return nil, errUnsupportedBundle
			}
			target := desc.one(1).data
			fields, e := readBundleFields(target)
			if e != nil {
				return nil, e
			}
			var dims uint8
			for _, f := range fields {
				switch f.num {
				case 1:
					dims |= 1
				case 4:
					dims |= 2
				}
			}
			requiredDims |= dims
			ok, e := matchesBundleTarget(target, false, spec)
			if e != nil {
				return nil, e
			}
			if !ok {
				continue
			}
			matchedDims |= dims
			if seen[file] {
				return nil, errInvalidBundle
			}
			seen[file] = true
			if len(desc[4]) != 0 {
				st, e := parseBundleRecord(desc.one(4).data, map[int]bundleKind{1: bundleRepeated, 3: bundleBytes})
				if e != nil {
					return nil, e
				}
				if len(st.one(3).data) != 0 {
					return nil, errUnsupportedBundle
				}
				masters++
			} else {
				split, e := parseBundleRecord(desc.one(3).data, map[int]bundleKind{1: bundleBytes, 2: bundleNumber})
				if e != nil {
					return nil, e
				}
				if split.one(2).value > 1 {
					return nil, errInvalidBundle
				}
				if split.one(2).value == 1 {
					masters++
				}
			}
			paths = append(paths, file)
		}
		if !instant && (masters != 1 || requiredDims != matchedDims) {
			return nil, errIncompatibleBundle
		}
	}
	if instant && normal || standalone && len(paths) != 1 {
		return nil, errUnsupportedBundle
	}
	if instant {
		return nil, nil
	}
	if !modules["base"] || len(paths) == 0 {
		return nil, errIncompatibleBundle
	}
	for _, dep := range deps {
		if !modules[dep] {
			return nil, errUnsupportedBundle
		}
	}
	return paths, nil
}

// 只有清单里确实仅有这个未定向的 standalone 变体时，才跳过读手机属性。
func unconditionalUniversal(raw []byte) bool {
	toc, err := parseBundleRecord(raw, tocSchema)
	if err != nil || len(toc[1]) != 1 {
		return false
	}
	v, err := parseBundleRecord(toc[1][0].data, variantSchema)
	if err != nil || len(v.one(1).data) != 0 || len(v[2]) != 1 {
		return false
	}
	set, err := parseBundleRecord(v[2][0].data, apkSetSchema)
	if err != nil || len(set[2]) != 1 {
		return false
	}
	desc, err := parseBundleRecord(set[2][0].data, descriptionSchema)
	if err != nil || len(desc[4]) != 1 || len(desc.one(1).data) != 0 {
		return false
	}
	paths, err := bundleAPKPaths(raw, bundleDeviceSpec{})
	return err == nil && len(paths) == 1 && paths[0] == "universal.apk"
}
