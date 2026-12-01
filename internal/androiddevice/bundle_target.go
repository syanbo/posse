package androiddevice

import (
	"math"
	"slices"
	"strings"

	"golang.org/x/text/language"
)

// 对应 Google bundletool 的 targeting.proto。Variant 和 APK 为相同维度分配了不同字段号。
const (
	targetSDK = iota + 1
	targetABI
	targetDensity
	targetLanguage
)

func matchesBundleTarget(raw []byte, variant bool, spec bundleDeviceSpec) (bool, error) {
	fields, err := readBundleFields(raw)
	if err != nil {
		return false, err
	}
	dimensions := [...]int{0, targetABI, 0, targetLanguage, targetDensity, targetSDK}
	if variant {
		dimensions = [...]int{0, targetSDK, targetABI, targetDensity, 0, 0}
	}
	var seen [5]bool
	matches, compatible := true, true
	for _, f := range fields {
		if f.num < 1 || f.num >= len(dimensions) || dimensions[f.num] == 0 {
			return false, errUnsupportedBundle
		}
		k := dimensions[f.num]
		if f.wire != 2 || seen[k] {
			return false, errInvalidBundle
		}
		seen[k] = true
		var match bool
		switch k {
		case targetSDK:
			match, err = matchBundleSDK(f.data, spec.SDK)
		case targetABI:
			match, err = matchBundleABI(f.data, spec.ABIs)
		case targetDensity:
			match, err = matchBundleDensity(f.data, spec.Density)
		case targetLanguage:
			match, err = matchBundleLanguage(f.data, spec.Locales)
		}
		if err == errIncompatibleBundle {
			compatible = false
		} else if err != nil {
			return false, err
		}
		matches = matches && match
	}
	if !compatible {
		return false, errIncompatibleBundle
	}
	return matches, nil
}

// 各维度的 value 与 alternatives 都是重复的 length-delimited 字段。
func bundleCandidates[T comparable](raw []byte, decode func([]byte) (T, error)) (values, alternatives []T, err error) {
	fields, err := readBundleFields(raw)
	if err != nil {
		return nil, nil, err
	}
	for _, f := range fields {
		if f.num != 1 && f.num != 2 {
			return nil, nil, errUnsupportedBundle
		}
		if f.wire != 2 {
			return nil, nil, errInvalidBundle
		}
		v, err := decode(f.data)
		if err != nil {
			return nil, nil, err
		}
		if f.num == 1 {
			values = append(values, v)
		} else {
			alternatives = append(alternatives, v)
		}
	}
	return values, alternatives, nil
}

func bundleScalar(raw []byte, wire, lastField int) (bundleField, bool, error) {
	fields, err := readBundleFields(raw)
	if err != nil {
		return bundleField{}, false, err
	}
	if len(fields) == 0 {
		return bundleField{}, false, nil
	}
	for _, f := range fields {
		if f.num < 1 || f.num > lastField {
			return bundleField{}, false, errUnsupportedBundle
		}
		if f.wire != wire {
			return bundleField{}, false, errInvalidBundle
		}
	}
	if len(fields) != 1 {
		return bundleField{}, false, errInvalidBundle
	}
	return fields[0], true, nil
}

func bundleSDKMin(raw []byte) (int, error) {
	minimum, present, err := bundleScalar(raw, 2, 1)
	if err != nil || !present {
		return 0, err
	}
	f, present, err := bundleScalar(minimum.data, 0, 1)
	if err != nil || !present {
		return 0, err
	}
	if f.value > math.MaxInt32 {
		return 0, errInvalidBundle
	}
	return int(f.value), nil
}

func matchBundleSDK(raw []byte, sdk int) (bool, error) {
	values, alt, err := bundleCandidates(raw, bundleSDKMin)
	if err != nil {
		return false, err
	}
	if len(values) > 1 {
		return false, errInvalidBundle
	}
	if len(values)+len(alt) == 0 {
		return true, nil
	}
	if sdk <= 0 {
		return false, errUnsupportedBundle
	}
	minimum := 0
	if len(values) != 0 {
		minimum = values[0]
	}
	fits := minimum <= sdk
	for _, a := range alt {
		if a <= sdk && (a > minimum || !fits) {
			return false, nil
		}
	}
	if !fits {
		return false, errIncompatibleBundle
	}
	return true, nil
}

var bundleABIs = [...]string{"", "armeabi", "armeabi-v7a", "arm64-v8a", "x86", "x86_64", "mips", "mips64", "riscv64"}

func bundleABI(raw []byte) (string, error) {
	f, ok, err := bundleScalar(raw, 0, 1)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errInvalidBundle
	}
	if f.value == 0 || f.value >= uint64(len(bundleABIs)) {
		return "", errUnsupportedBundle
	}
	return bundleABIs[f.value], nil
}

func matchBundleABI(raw []byte, device []string) (bool, error) {
	values, alt, err := bundleCandidates(raw, bundleABI)
	if err != nil {
		return false, err
	}
	if len(values)+len(alt) == 0 {
		return true, nil
	}
	available := map[string]bool{}
	for _, v := range values {
		available[v] = true
	}
	for _, v := range alt {
		if available[v] {
			return false, errInvalidBundle
		}
		available[v] = false
	}
	if len(device) == 0 {
		return false, errUnsupportedBundle
	}
	for _, abi := range device {
		if !slices.Contains(bundleABIs[1:], abi) {
			return false, errUnsupportedBundle
		}
		if match, found := available[abi]; found {
			return match, nil
		}
	}
	return false, errIncompatibleBundle
}

func bundleDPI(raw []byte) (int, error) {
	aliases := [...]int{0, 65535, 120, 160, 213, 240, 320, 480, 640}
	f, ok, err := bundleScalar(raw, 0, 2)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, errInvalidBundle
	}
	switch f.num {
	case 1:
		if f.value >= uint64(len(aliases)) {
			return 0, errUnsupportedBundle
		}
		return aliases[f.value], nil
	case 2:
		if f.value > 65535 {
			return 0, errInvalidBundle
		}
		return int(f.value), nil
	default:
		return 0, errUnsupportedBundle
	}
}

func betterBundleDPI(a, b, want int) int {
	if a == b || a == 65534 {
		return a
	}
	if b == 65534 {
		return b
	}
	lo, hi := min(a, b), max(a, b)
	switch {
	case want >= hi:
		return hi
	case want <= lo:
		return lo
	case int64(2*lo-want)*int64(hi) > int64(want)*int64(want):
		return lo
	default:
		return hi
	}
}

func matchBundleDensity(raw []byte, device int) (bool, error) {
	values, alt, err := bundleCandidates(raw, bundleDPI)
	if err != nil {
		return false, err
	}
	if len(values)+len(alt) == 0 {
		return true, nil
	}
	if device <= 0 || device >= 65535 {
		return false, errUnsupportedBundle
	}
	if device == 65534 {
		device = 160
	}
	all := append(slices.Clone(values), alt...)
	best := all[0]
	for _, dpi := range all[1:] {
		best = betterBundleDPI(best, dpi, device)
	}
	return slices.Contains(values, best), nil
}

func bundleLanguage(raw []byte) (string, error) {
	if len(raw) < 2 || len(raw) > 8 {
		return "", errInvalidBundle
	}
	for _, c := range raw {
		if c < 'a' || c > 'z' {
			return "", errInvalidBundle
		}
	}
	return string(raw), nil
}

func matchBundleLanguage(raw []byte, device []string) (bool, error) {
	values, alt, err := bundleCandidates(raw, bundleLanguage)
	if err != nil {
		return false, err
	}
	if len(values)+len(alt) == 0 {
		return true, nil
	}
	if len(device) == 0 {
		return false, errUnsupportedBundle
	}
	for _, tag := range device {
		parsed, err := language.Raw.Parse(strings.ReplaceAll(tag, "_", "-"))
		if err != nil {
			return false, errUnsupportedBundle
		}
		base, _, _ := parsed.Raw()
		code := base.String()
		switch code {
		case "iw":
			code = "he"
		case "in":
			code = "id"
		case "ji":
			code = "yi"
		}
		if len(values) > 0 && slices.Contains(values, code) || len(values) == 0 && !slices.Contains(alt, code) {
			return true, nil
		}
	}
	return false, nil
}
