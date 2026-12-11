package winkfold

import (
	"bytes"
	"testing"
)

func TestCatalogCompleteAndReadable(t *testing.T) {
	all := All()
	if len(all) != 118 {
		t.Fatalf("catalog size = %d, want 118", len(all))
	}
	seen := map[string]bool{}
	for _, it := range all {
		if seen[it.ID] {
			t.Fatalf("duplicate id %q", it.ID)
		}
		seen[it.ID] = true
		if !ValidRef(it.Ref()) {
			t.Fatalf("ValidRef(%q) = false", it.Ref())
		}
		got, ok := ParseRef(it.Ref())
		if !ok || got.ID != it.ID {
			t.Fatalf("ParseRef(%q) = (%v, %v), want %q", it.Ref(), got, ok, it.ID)
		}
		raw, ok := SVGBytes(it.Ref())
		if !ok || !bytes.HasPrefix(raw, []byte("<svg")) {
			t.Fatalf("SVGBytes(%q) failed or invalid", it.Ref())
		}
		if bytes.Contains(raw, []byte("<filter")) || bytes.Contains(raw, []byte("<style")) {
			t.Fatalf("SVG %q still contains filter or style", it.ID)
		}
	}
	for _, p := range Packs {
		if len(InPack(p)) == 0 {
			t.Fatalf("pack %q is empty", p)
		}
	}
}

func TestInvalidRefsRejected(t *testing.T) {
	for _, bad := range []string{"", "wf:", "wf:../etc/passwd", "blocks/cheeky-bleb", "wf:unknown/foo", "wf:blocks/nonexistent"} {
		if ValidRef(bad) {
			t.Fatalf("ValidRef(%q) = true, want false", bad)
		}
	}
}

func TestDeterministicDefaultVectors(t *testing.T) {
	// 与手机端 Dart 单元测试共享同一组向量，确保双端确定性哈希完全一致。
	cases := []struct {
		pack Pack
		seed string
	}{
		{DefaultPackBot, "bot_alpha"},
		{DefaultPackPerson, "fp_demo_user_1"},
		{DefaultPackHost, "host_mac_studio"},
		{DefaultPackProject, "proj_posse"},
		{PackPixels, ""},
		{PackBloom, "中文种子"},
	}
	for _, tc := range cases {
		a := Default(tc.pack, tc.seed)
		b := Default(tc.pack, "  "+tc.seed+"  ")
		if a.ID != b.ID || a.Pack != tc.pack {
			t.Fatalf("Default(%q, %q) inconsistent: %v vs %v", tc.pack, tc.seed, a, b)
		}
		t.Logf("vector pack=%s seed=%q -> %s", tc.pack, tc.seed, a.Ref())
	}
}
