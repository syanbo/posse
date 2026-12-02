package androiddevice

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestParseTopActivity(t *testing.T) {
	samples := []struct {
		raw  string
		pkg  string
		act  string
		want bool
	}{
		{
			raw:  "  topResumedActivity=ActivityRecord{abc u0 com.demo.app/.MainActivity t42}\n",
			pkg:  "com.demo.app",
			act:  "com.demo.app/com.demo.app.MainActivity",
			want: true,
		},
		{
			raw:  "  mCurrentFocus=Window{123 u0 com.android.settings/com.android.settings.SubSettings}\n",
			pkg:  "com.android.settings",
			act:  "com.android.settings/com.android.settings.SubSettings",
			want: true,
		},
		{
			raw:  "  mCurrentFocus=null\n",
			want: false,
		},
		{
			raw:  "  state=0/0 flags=1/2\n",
			want: false,
		},
	}
	for _, tc := range samples {
		got, ok := parseTopActivity(tc.raw)
		if ok != tc.want {
			t.Fatalf("parseTopActivity(%q) ok=%v want=%v", tc.raw, ok, tc.want)
		}
		if ok && (got.Package != tc.pkg || got.Activity != tc.act) {
			t.Fatalf("got %+v, want %s / %s", got, tc.pkg, tc.act)
		}
	}
}

func TestDevToolsCommands(t *testing.T) {
	var seen [][]string
	d := Device{
		Serial: "dev1",
		Bridge: fakeBridge{fn: func(ctx context.Context, serial string, args ...string) (string, error) {
			seen = append(seen, args)
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "resolve-activity"):
				return "priority=0\ncom.demo.app/com.demo.app.HomeActivity\n", nil
			case strings.Contains(joined, "am start"):
				return "Starting: Intent { ... }\nStatus: ok\nActivity: com.demo.app/.HomeActivity\n", nil
			case strings.Contains(joined, "pidof"):
				return "12345\n", nil
			case strings.Contains(joined, "date +%s"):
				return "1700000100\n", nil
			case strings.Contains(joined, "logcat -d"):
				return "11-14 10:00:01.000 E/App(12345): boom1\n11-14 10:00:02.000 E/App(12345): boom2\n11-14 10:00:03.000 E/App(12345): boom3\n", nil
			default:
				return "", nil
			}
		}},
	}

	if err := d.LaunchTarget(context.Background(), "com.demo.app"); err != nil {
		t.Fatalf("LaunchTarget failed: %v", err)
	}
	if err := d.OpenURL(context.Background(), "myapp://detail/42?x=1"); err != nil {
		t.Fatalf("OpenURL failed: %v", err)
	}
	if err := d.OpenURL(context.Background(), "not a url"); err == nil {
		t.Fatal("expected OpenURL error for whitespace/missing scheme")
	}
	if err := d.StopApp(context.Background(), "com.demo.app"); err != nil {
		t.Fatalf("StopApp failed: %v", err)
	}
	logs, err := d.Logcat(context.Background(), LogcatOptions{
		Package: "com.demo.app",
		Level:   "E",
		Lines:   2,
		Since:   30 * time.Second,
	})
	if err != nil {
		t.Fatalf("Logcat failed: %v", err)
	}
	if !strings.Contains(logs, "boom2") || !strings.Contains(logs, "boom3") || strings.Contains(logs, "boom1") {
		t.Fatalf("expected last 2 lines, got: %q", logs)
	}
	// 验证使用了 --pid=12345、-T '1700000070.000' 与 '*:E'
	lastArgs := strings.Join(seen[len(seen)-1], " ")
	for _, want := range []string{"--pid=12345", "-T '1700000070.000'", "'*:E'"} {
		if !strings.Contains(lastArgs, want) {
			t.Fatalf("logcat args %q missing %q", lastArgs, want)
		}
	}
	// 拒绝 tag 命令注入与选项注入
	for _, badTag := range []string{";id;#", "$(reboot)", "-c", "a|b", "foo bar"} {
		if _, err := d.Logcat(context.Background(), LogcatOptions{Tag: badTag}); err == nil {
			t.Fatalf("expected Logcat to reject unsafe tag %q", badTag)
		}
	}
	// 合法 tag 必须被安全加引号且位于 -- 之后
	if _, err := d.Logcat(context.Background(), LogcatOptions{Tag: "MyTag.1", Level: "W"}); err != nil {
		t.Fatalf("valid tag failed: %v", err)
	}
	tagArgs := strings.Join(seen[len(seen)-1], " ")
	if !strings.Contains(tagArgs, "-s -- 'MyTag.1:W'") {
		t.Fatalf("unexpected tag logcat args: %q", tagArgs)
	}
}
