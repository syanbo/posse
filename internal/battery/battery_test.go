package battery

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParsePMSet(t *testing.T) {
	tests := []struct {
		name string
		out  string
		want *Status
		ok   bool
	}{
		{
			name: "charged on AC",
			out: "Now drawing from 'AC Power'\n" +
				" -InternalBattery-0 (id=23855203)\t100%; charged; 0:00 remaining present: true\n",
			want: &Status{Percent: 100, Plugged: true, Charging: false},
			ok:   true,
		},
		{
			name: "charging on AC",
			out: "Now drawing from 'AC Power'\n" +
				" -InternalBattery-0 (id=23855203)\t62%; charging; 1:15 remaining present: true\n",
			want: &Status{Percent: 62, Plugged: true, Charging: true},
			ok:   true,
		},
		{
			name: "AC attached not charging",
			out: "Now drawing from 'AC Power'\n" +
				" -InternalBattery-0 (id=23855203)\t80%; AC attached; not charging present: true\n",
			want: &Status{Percent: 80, Plugged: true, Charging: false},
			ok:   true,
		},
		{
			name: "discharging on battery",
			out: "Now drawing from 'Battery Power'\n" +
				" -InternalBattery-0 (id=23855203)\t18%; discharging; 1:10 remaining present: true\n",
			want: &Status{Percent: 18, Plugged: false, Charging: false},
			ok:   true,
		},
		{
			name: "finishing charge",
			out: "Now drawing from 'AC Power'\n" +
				" -InternalBattery-0 (id=23855203)\t99%; finishing charge; 0:05 remaining present: true\n",
			want: &Status{Percent: 99, Plugged: true, Charging: true},
			ok:   true,
		},
		{
			name: "desktop Mac without battery",
			out:  "Now drawing from 'AC Power'\n",
			want: nil,
			ok:   true,
		},
		{
			name: "glued present true without remaining time",
			out: "Now drawing from 'AC Power'\n" +
				" -InternalBattery-0 (id=23855203)\t50%; charging present: true\n",
			want: &Status{Percent: 50, Plugged: true, Charging: true},
			ok:   true,
		},
		{
			name: "first battery absent second present",
			out: "Now drawing from 'Battery Power'\n" +
				" -InternalBattery-0 (id=1)\t0%; not charging; (no estimate) present: false\n" +
				" -InternalBattery-1 (id=2)\t66%; discharging present: true\n",
			want: &Status{Percent: 66, Plugged: false, Charging: false},
			ok:   true,
		},
		{
			name: "battery not present",
			out: "Now drawing from 'AC Power'\n" +
				" -InternalBattery-0 (id=1)\t0%; not charging; (no estimate) present: false\n",
			want: nil,
			ok:   true,
		},
		{
			name: "empty output",
			out:  "",
			want: nil,
			ok:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParsePMSet(tc.out)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v (got=%+v)", ok, tc.ok, got)
			}
			if (got == nil) != (tc.want == nil) {
				t.Fatalf("got = %+v, want %+v", got, tc.want)
			}
			if got != nil && *got != *tc.want {
				t.Fatalf("got = %+v, want %+v", *got, *tc.want)
			}
		})
	}
}

func TestReadSysPowerSupply(t *testing.T) {
	writeEntry := func(root, name string, files map[string]string) {
		t.Helper()
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for k, v := range files {
			if err := os.WriteFile(filepath.Join(dir, k), []byte(v+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	t.Run("discharging laptop skips peripheral battery", func(t *testing.T) {
		root := t.TempDir()
		writeEntry(root, "AC", map[string]string{"type": "Mains", "online": "0"})
		writeEntry(root, "BAT0", map[string]string{
			"type": "Battery", "present": "1", "capacity": "47", "status": "Discharging",
		})
		writeEntry(root, "hid-mouse", map[string]string{
			"type": "Battery", "scope": "Device", "present": "1", "capacity": "10", "status": "Discharging",
		})

		got, ok := ReadSysPowerSupply(root)
		if !ok || got == nil {
			t.Fatalf("got (%+v, %v), want status", got, ok)
		}
		want := Status{Percent: 47, Plugged: false, Charging: false}
		if *got != want {
			t.Fatalf("got %+v, want %+v", *got, want)
		}
	})

	t.Run("charging with dual batteries", func(t *testing.T) {
		root := t.TempDir()
		writeEntry(root, "AC", map[string]string{"type": "Mains", "online": "1"})
		writeEntry(root, "BAT0", map[string]string{
			"type": "Battery", "scope": "System", "present": "1", "capacity": "80", "status": "Charging",
		})
		writeEntry(root, "BAT1", map[string]string{
			"type": "Battery", "present": "1", "capacity": "60", "status": "Not charging",
		})

		got, ok := ReadSysPowerSupply(root)
		if !ok || got == nil {
			t.Fatalf("got (%+v, %v), want status", got, ok)
		}
		want := Status{Percent: 70, Plugged: true, Charging: true}
		if *got != want {
			t.Fatalf("got %+v, want %+v", *got, want)
		}
	})

	t.Run("USB-C PD online with Unknown threshold status", func(t *testing.T) {
		root := t.TempDir()
		writeEntry(root, "AC", map[string]string{"type": "Mains", "online": "0"})
		writeEntry(root, "ucsi-source-psy-USBC000:001", map[string]string{"type": "USB_PD", "online": "1"})
		writeEntry(root, "BAT0", map[string]string{
			"type": "Battery", "present": "1", "capacity": "80", "status": "Unknown",
		})
		got, ok := ReadSysPowerSupply(root)
		if !ok || got == nil {
			t.Fatalf("got (%+v, %v), want status", got, ok)
		}
		want := Status{Percent: 80, Plugged: true, Charging: false}
		if *got != want {
			t.Fatalf("got %+v, want %+v", *got, want)
		}
	})

	t.Run("server without batteries", func(t *testing.T) {
		root := t.TempDir()
		writeEntry(root, "AC", map[string]string{"type": "Mains", "online": "1"})
		got, ok := ReadSysPowerSupply(root)
		if !ok || got != nil {
			t.Fatalf("got (%+v, %v), want (nil, true)", got, ok)
		}
	})
}

func TestReaderCacheAndAsyncRefresh(t *testing.T) {
	now := time.Date(2026, 12, 8, 19, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	gate := make(chan struct{})
	done := make(chan struct{})

	r := &Reader{
		ttl:     15 * time.Second,
		timeout: time.Second,
		now:     func() time.Time { return now },
		probe: func(ctx context.Context) (*Status, bool) {
			n := calls.Add(1)
			if n == 1 {
				return &Status{Percent: 80, Plugged: false}, true
			}
			<-gate
			defer close(done)
			return &Status{Percent: 79, Plugged: true, Charging: true}, true
		},
	}

	first := r.Current()
	if first == nil || first.Percent != 80 || first.Plugged {
		t.Fatalf("first = %+v", first)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}

	// TTL 内命中缓存，不重复探测。
	now = now.Add(10 * time.Second)
	second := r.Current()
	if second == nil || second.Percent != 80 || calls.Load() != 1 {
		t.Fatalf("second = %+v calls=%d", second, calls.Load())
	}

	// TTL 过期后立即返回旧值并在后台异步刷新，不阻塞调用方。
	now = now.Add(10 * time.Second)
	stale := r.Current()
	if stale == nil || stale.Percent != 80 {
		t.Fatalf("stale = %+v, want 80", stale)
	}
	close(gate)
	<-done

	// 等刷新写回后拿到新值。
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		cur := r.Current()
		if cur != nil && cur.Percent == 79 && cur.Plugged && cur.Charging {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("refreshed value never observed: %+v", r.Current())
}

func TestReaderConcurrentInitialFetch(t *testing.T) {
	gate := make(chan struct{})
	started := make(chan struct{})
	var calls atomic.Int32

	r := &Reader{
		ttl:     15 * time.Second,
		timeout: time.Second,
		now:     time.Now,
		probe: func(ctx context.Context) (*Status, bool) {
			if calls.Add(1) == 1 {
				close(started)
				<-gate
			}
			return &Status{Percent: 91, Plugged: true}, true
		},
	}

	var wg sync.WaitGroup
	results := make([]*Status, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		results[0] = r.Current()
	}()
	<-started
	go func() {
		defer wg.Done()
		results[1] = r.Current()
	}()
	// 让第二个调用方进入等待通道后再放行首次探测。
	time.Sleep(15 * time.Millisecond)
	close(gate)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
	for i, got := range results {
		if got == nil || got.Percent != 91 || !got.Plugged {
			t.Fatalf("results[%d] = %+v, want 91%% plugged", i, got)
		}
	}
}
