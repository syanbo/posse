package usage

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Grok 2.x（与 Cursor 合并后）用 cursor.com 账号登录时，本地不留用量，只能向 Cursor 查：和 grok usage 一样调
// DashboardService 的 GetCurrentPeriodUsage（本期用了百分之几、花了多少、计费周期）和 GetPlanInfo（套餐名）。
// token 是 grok 登录时写进 $GROK_HOME/auth.json 的 cursor::session，只读不续：过期了就跳过，等 grok 自己刷新。

const cursorAPI = "https://api2.cursor.sh/aiserver.v1.DashboardService/"

// ErrGrokNoCursorSession 是 grok 没有用 cursor.com 账号登录（auth.json 里没有 cursor::session）。
var ErrGrokNoCursorSession = errors.New("grok is not signed in with a cursor.com account")

// GrokCursorToken 从 grok 的 auth.json 读 cursor.com 会话的 access token。
func GrokCursorToken(grokHome string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(grokHome, "auth.json"))
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrGrokNoCursorSession
	}
	if err != nil {
		return "", err
	}
	var auth map[string]struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(raw, &auth); err != nil {
		return "", fmt.Errorf("grok auth.json: %w", err)
	}
	token := strings.TrimSpace(auth["cursor::session"].Key)
	if token == "" {
		return "", ErrGrokNoCursorSession
	}
	return token, nil
}

// tokenExpired 看 JWT 的 exp；解不出来时当没过期，交给接口去判断。
func tokenExpired(token string, now time.Time) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(b, &claims) != nil || claims.Exp == 0 {
		return false
	}
	return now.Unix() >= claims.Exp-60
}

// FetchGrokCloud 向 Cursor 查一次 Grok 套餐的用量。
func FetchGrokCloud(ctx context.Context, client *http.Client, token string, now time.Time) (Usage, error) {
	if tokenExpired(token, now) {
		return Usage{}, errors.New("grok cursor.com token expired")
	}
	raw, err := cursorCall(ctx, client, token, "GetCurrentPeriodUsage")
	if err != nil {
		return Usage{}, err
	}
	u, ok := cursorUsage(raw, now)
	if !ok {
		return Usage{}, errors.New("cursor: no plan usage in response")
	}
	// 套餐名拿不到不影响用量
	if raw, err := cursorCall(ctx, client, token, "GetPlanInfo"); err == nil {
		u.Plan = cursorPlan(raw)
	}
	return u, nil
}

// cursorPlan 是套餐名带月费，照 Cursor 给的原样写成 "Ultra $200/mo"，界面显示时按语言换掉 /mo。
// 月费和套餐内用量（planUsage.limit，Ultra 是 $400）不是一回事，放在套餐名旁边免得混。
func cursorPlan(raw []byte) string {
	var p struct {
		PlanInfo struct {
			PlanName string `json:"planName"`
			Price    string `json:"price"`
		} `json:"planInfo"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	name := strings.TrimSpace(p.PlanInfo.PlanName)
	price := strings.TrimSpace(p.PlanInfo.Price)
	if name == "" || price == "" || strings.EqualFold(name, price) {
		return name
	}
	return name + " " + price
}

func cursorCall(ctx context.Context, client *http.Client, token, method string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cursorAPI+method, bytes.NewReader([]byte("{}")))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cursor %s: HTTP %d", method, resp.StatusCode)
	}
	return b, nil
}

// cursorUsage 解析 GetCurrentPeriodUsage：planUsage 的金额单位是美分，计费周期是毫秒时间戳。
func cursorUsage(raw []byte, now time.Time) (Usage, bool) {
	var r struct {
		Enabled   *bool `json:"enabled"`
		PlanUsage *struct {
			TotalSpend   num `json:"totalSpend"`
			Limit        num `json:"limit"`
			Remaining    num `json:"remaining"`
			TotalPercent num `json:"totalPercentUsed"`
			AutoPercent  num `json:"autoPercentUsed"`
			APIPercent   num `json:"apiPercentUsed"`
		} `json:"planUsage"`
		SpendLimit *struct {
			IndividualUsed  num `json:"individualUsed"`
			IndividualLimit num `json:"individualLimit"`
			PooledUsed      num `json:"pooledUsed"`
			PooledLimit     num `json:"pooledLimit"`
		} `json:"spendLimitUsage"`
		CycleStart num `json:"billingCycleStart"`
		CycleEnd   num `json:"billingCycleEnd"`
	}
	if json.Unmarshal(raw, &r) != nil || r.PlanUsage == nil || (r.Enabled != nil && !*r.Enabled) {
		return Usage{}, false
	}
	p := r.PlanUsage
	spent := p.TotalSpend.v
	if !p.TotalSpend.ok && p.Limit.ok && p.Remaining.ok {
		spent = p.Limit.v - p.Remaining.v
	}
	var percent float64
	switch {
	case p.TotalPercent.ok:
		percent = p.TotalPercent.v
	case p.Limit.ok && p.Limit.v > 0:
		percent = spent / p.Limit.v * 100
	default:
		return Usage{}, false
	}
	w := Window{Percent: clampPercent(percent), ResetsAt: epochMs(r.CycleEnd.v)}
	if start := epochMs(r.CycleStart.v); start > 0 && w.ResetsAt > start {
		w.Minutes = int((w.ResetsAt - start) / 60000)
	}
	// 一次 GetCurrentPeriodUsage 的整份回复（请求失败、解析不了时走不到这里）：分池百分比和 spendLimitUsage
	// 不在就是这个账户确实没有（套餐没分池、没开按量付费）
	u := Usage{Agent: "grok", Windows: []Window{w}, UpdatedAt: now.UnixMilli(), Covers: CoverPools | CoverOnDemand}
	// 套餐里 Auto 和第三方模型（API）各是一池，分别有百分比
	for _, pool := range []struct {
		name string
		v    num
	}{{"Auto", p.AutoPercent}, {"API", p.APIPercent}} {
		if pool.v.ok {
			u.Windows = append(u.Windows, Window{Percent: clampPercent(pool.v.v), Minutes: w.Minutes, ResetsAt: w.ResetsAt, Name: pool.name})
		}
	}
	if p.Limit.ok && p.Limit.v > 0 {
		u.Spend = &Spend{Used: spent, Limit: p.Limit.v}
	}
	if sl := r.SpendLimit; sl != nil {
		used, limit := sl.IndividualUsed.v, sl.IndividualLimit.v
		if limit == 0 && sl.PooledLimit.v > 0 {
			used, limit = sl.PooledUsed.v, sl.PooledLimit.v
		}
		if used > 0 || limit > 0 {
			u.OnDemand = &Spend{Used: used, Limit: limit}
		}
	}
	return u, true
}
