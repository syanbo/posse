package androiddevice

import (
	"context"
	"strings"
	"testing"
)

func TestValidateDumpsysArgsWhitelist(t *testing.T) {
	allowed := []struct {
		svc  string
		args []string
	}{
		{"window", nil},
		{"window", []string{"windows"}},
		{"window", []string{"displays"}},
		{"window", []string{"policy"}},
		{"window", []string{"visible"}},
		{"display", nil},
		{"input", nil},
		{"power", nil},
		{"battery", nil},
		{"SurfaceFlinger", nil},
		{"SurfaceFlinger", []string{"--list"}},
		{"SurfaceFlinger", []string{"--latency", "com.demo.app/com.demo.MainActivity#0"}},
		{"gfxinfo", []string{"com.demo.app"}},
		{"gfxinfo", []string{"com.demo.app", "framestats"}},
		{"activity", []string{"activities"}},
		{"activity", []string{"top"}},
		{"activity", []string{"exit-info", "com.demo.app"}},
		{"meminfo", nil},
		{"meminfo", []string{"com.demo.app"}},
		{"meminfo", []string{"12345"}},
		{"package", []string{"com.demo.app"}},
	}
	for _, tc := range allowed {
		if err := ValidateDumpsysArgs(tc.svc, tc.args); err != nil {
			t.Errorf("expected allowed (%s %v), got err: %v", tc.svc, tc.args, err)
		}
	}

	rejected := []struct {
		svc  string
		args []string
	}{
		{"battery", []string{"set", "level", "50"}},
		{"battery", []string{"unplug"}},
		{"battery", []string{"reset"}},
		{"gfxinfo", []string{"com.demo.app", "reset"}},
		{"gfxinfo", nil},
		{"SurfaceFlinger", []string{"--latency-clear"}},
		{"SurfaceFlinger", []string{"--timestats", "-enable"}},
		{"SurfaceFlinger", []string{"--latency", "-badflag"}},
		{"activity", []string{"service", "com.demo.app/.Svc", "do-something"}},
		{"activity", nil},
		{"meminfo", []string{"--unreachable", "12345"}},
		{"package", nil},
		{"usagestats", nil},
		{"netpolicy", nil},
		{"connectivity", nil},
		{"window", []string{"windows;rm -rf /"}},
	}
	for _, tc := range rejected {
		if err := ValidateDumpsysArgs(tc.svc, tc.args); err == nil {
			t.Errorf("expected rejected (%s %v), but allowed", tc.svc, tc.args)
		}
	}
}

type dumpsysFakeBridge struct {
	lastArgs []string
	out      string
}

func (b *dumpsysFakeBridge) DeviceCommand(_ context.Context, _ string, args ...string) (string, error) {
	b.lastArgs = append([]string(nil), args...)
	return b.out, nil
}

func TestDumpsysOnDeviceTruncationAndProps(t *testing.T) {
	br := &dumpsysFakeBridge{out: "abcdefghijK"}
	dev := Device{Bridge: br, Serial: "SER1"}
	res, err := dev.Dumpsys(context.Background(), "window", []string{"windows"}, DumpsysOptions{
		Grep:     "mFrame",
		MaxBytes: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || res.Content != "abcdefghij" || res.ShownBytes != 10 {
		t.Fatalf("unexpected dumpsys result: %+v", res)
	}
	joined := strings.Join(br.lastArgs, " ")
	if !strings.Contains(joined, "dumpsys") || !strings.Contains(joined, "window") || !strings.Contains(joined, "windows") || !strings.Contains(joined, "head -c") {
		t.Fatalf("unexpected shell command: %s", joined)
	}

	br.out = "[ro.build.version.release]: [12]\n[hw_sc.build.platform.version]: [4.2.0]\n[sys.boot_completed]: [1]\n"
	props, err := dev.Props(context.Background(), "hw_sc.")
	if err != nil {
		t.Fatal(err)
	}
	if len(props) != 1 || props["hw_sc.build.platform.version"] != "4.2.0" {
		t.Fatalf("unexpected filtered props: %+v", props)
	}
	if _, err := dev.PropValue(context.Background(), "bad;key"); err == nil {
		t.Fatal("expected invalid prop key to fail")
	}
}
