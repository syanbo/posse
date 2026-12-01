package androiddevice

import (
	"encoding/binary"
	"errors"
	"testing"
)

func targetField(num int, b []byte) []byte {
	p := binary.AppendUvarint(nil, uint64(num<<3|2))
	return append(binary.AppendUvarint(p, uint64(len(b))), b...)
}

func targetNumber(num, n int) []byte {
	return binary.AppendUvarint(binary.AppendUvarint(nil, uint64(num<<3)), uint64(n))
}

func targetLevels(base, alternative int) []byte {
	sdk := func(n int) []byte { return targetField(1, targetNumber(1, n)) }
	return append(targetField(1, sdk(base)), targetField(2, sdk(alternative))...)
}

func TestBundleDeviceTargeting(t *testing.T) {
	spec := bundleDeviceSpec{SDK: 32, Density: 400, ABIs: []string{"arm64-v8a", "armeabi-v7a"}, Locales: []string{"zh-Hans-CN", "en-US"}}
	enum := func(value, alternate int) []byte {
		return append(targetField(1, targetNumber(1, value)), targetField(2, targetNumber(1, alternate))...)
	}
	for _, tc := range []struct {
		name    string
		variant bool
		raw     []byte
		match   bool
		err     error
	}{
		{"generic", true, nil, true, nil},
		{"best sdk", true, targetField(1, targetLevels(30, 21)), true, nil},
		{"prefer newer sdk", false, targetField(5, targetLevels(21, 30)), false, nil},
		{"fallback downward", true, targetField(1, targetLevels(33, 23)), false, nil},
		{"all require newer", true, targetField(1, targetLevels(34, 33)), false, errIncompatibleBundle},
		{"device prefers arm64", false, targetField(1, enum(3, 2)), true, nil},
		{"alternate arm64 before arm32", true, targetField(2, enum(2, 3)), false, nil},
		{"no matching abi", false, targetField(1, enum(4, 5)), false, errIncompatibleBundle},
		{"density favors downscale", true, targetField(3, enum(7, 6)), true, nil},
		{"density rejects lower", false, targetField(4, enum(6, 7)), false, nil},
		{"explicit dpi", false, targetField(4, append(targetField(1, targetNumber(2, 400)), targetField(2, targetNumber(2, 520))...)), true, nil},
		{"anydpi wins", false, targetField(4, append(targetField(1, targetNumber(2, 65534)), targetField(2, targetNumber(2, 400))...)), true, nil},
		{"positive locale ignores alternative", false, targetField(3, append(targetField(1, []byte("zh")), targetField(2, []byte("en"))...)), true, nil},
		{"fallback when one locale uncovered", false, targetField(3, targetField(2, []byte("en"))), true, nil},
		{"fallback fully covered", false, targetField(3, append(targetField(2, []byte("zh")), targetField(2, []byte("en"))...)), false, nil},
		{"known future dimension", false, targetField(6, nil), false, errUnsupportedBundle},
		{"unknown nested alias", false, targetField(1, targetField(1, targetNumber(1, 99))), false, errUnsupportedBundle},
		{"truncated targeting", false, []byte{10, 16, 1}, false, errInvalidBundle},
		{"conflicting SDK", true, targetField(1, append(targetField(1, nil), targetField(1, nil)...)), false, errInvalidBundle},
		{"bad abi values", true, targetField(2, enum(3, 3)), false, errInvalidBundle},
		{"all dimensions required", true, append(targetField(1, targetLevels(21, 30)), targetField(3, enum(7, 6))...), false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := matchesBundleTarget(tc.raw, tc.variant, spec)
			if got != tc.match || !errors.Is(err, tc.err) {
				t.Fatalf("matched %v, err %v; want %v, %v", got, err, tc.match, tc.err)
			}
		})
	}
	// 按距目标密度的绝对差会选错；Framework 在中间值倾向向下缩图。
	if got := betterBundleDPI(320, 480, 390); got != 480 {
		t.Fatalf("density = %d", got)
	}
	if got := betterBundleDPI(320, 480, 345); got != 320 {
		t.Fatalf("density = %d", got)
	}
}
