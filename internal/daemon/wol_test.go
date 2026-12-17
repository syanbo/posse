package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"posse/internal/desk"
	"posse/internal/rpc"
)

func TestWoLRelayRateLimitAndValidation(t *testing.T) {
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC)
	var sentMACs []string
	d := &Daemon{}
	d.wol.now = func() time.Time { return now }
	d.wol.send = func(mac, subnetHint string) (desk.WoLLANInfo, error) {
		sentMACs = append(sentMACs, mac)
		return desk.WoLLANInfo{
			Interface: "en0",
			MAC:       "11:22:33:44:55:66",
			IP:        "172.31.10.2",
			Subnet:    "172.31.10.0/24",
			Broadcast: "172.31.10.255",
		}, nil
	}

	raw, _ := json.Marshal(map[string]any{"mac": "aa:bb:cc:dd:ee:ff", "subnet": "172.31.10.0/24"})
	// NH-2A-3：非法参数先报错且不消耗限流配额，紧随其后的合法请求必须立刻成功
	badRaw0, _ := json.Marshal(map[string]any{"mac": "00:00:00:00:00:00"})
	if _, err := d.wolRelayRPC(context.Background(), badRaw0); err == nil {
		t.Fatal("expected zero MAC to be rejected")
	}
	// 第 1 次成功
	res, err := d.wolRelayRPC(context.Background(), raw)
	if err != nil {
		t.Fatalf("first wol.relay failed: %v", err)
	}
	got := res.(WoLRelayResult)
	if !got.Sent || got.Broadcast != "172.31.10.255" {
		t.Fatalf("unexpected WoLRelayResult: %+v", got)
	}

	// 同秒内第 2 次必须命中 1/sec 限流
	now = now.Add(500 * time.Millisecond)
	_, err = d.wolRelayRPC(context.Background(), raw)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodeBusy {
		t.Fatalf("sub-second wol.relay err = %v, want rpc.CodeBusy", err)
	}

	// 每隔 2 秒连续发送第 2..10 次全部成功，第 11 次（仍在 1 分钟窗口内）必须命中 10/min 限流
	for i := 2; i <= 10; i++ {
		now = now.Add(2 * time.Second)
		if _, err := d.wolRelayRPC(context.Background(), raw); err != nil {
			t.Fatalf("wol.relay #%d failed: %v", i, err)
		}
	}
	now = now.Add(2 * time.Second)
	_, err = d.wolRelayRPC(context.Background(), raw)
	if !errors.As(err, &re) || re.Code != rpc.CodeBusy {
		t.Fatalf("11th/min wol.relay err = %v, want rpc.CodeBusy", err)
	}

	// 跨过 1 分钟滑窗后恢复可用，但非法 MAC 必须被拒
	now = now.Add(time.Minute)
	badRaw, _ := json.Marshal(map[string]any{"mac": "00:00:00:00:00:00"})
	if _, err := d.wolRelayRPC(context.Background(), badRaw); err == nil {
		t.Fatal("expected zero MAC to be rejected")
	}

	// 验证 wol.info / wol.relay 在 rpc.DesktopMethod 中的读写权限分类
	if w, ok := rpc.DesktopMethod("wol.info"); !ok || w {
		t.Fatalf("wol.info DesktopMethod = (write=%v, ok=%v), want (false, true)", w, ok)
	}
	if w, ok := rpc.DesktopMethod("wol.relay"); !ok || !w {
		t.Fatalf("wol.relay DesktopMethod = (write=%v, ok=%v), want (true, true)", w, ok)
	}
	if len(sentMACs) != 10 {
		t.Fatalf("sentMACs count = %d, want 10", len(sentMACs))
	}
}
