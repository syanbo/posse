//go:build darwin

package text

import "testing"

func TestPosseCFStringInvalidUTF8(t *testing.T) {
	if err := loadCoreText(); err != nil {
		t.Fatal(err)
	}
	gbk := string([]byte{0xD3, 0xC3, 0xBB, 0xA7, 'a'})
	s := cfString(gbk)
	if s == 0 {
		t.Fatal("cfString returned NULL for invalid UTF-8")
	}
	defer ct.release(s)
	if got, want := goString(s), string([]rune(gbk)); got != want {
		t.Fatalf("goString(cfString(gbk)) = %q, want %q", got, want)
	}
}
