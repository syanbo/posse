package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// AntigravityAuthPath 是 agy 的本地 OAuth 凭据路径。
func AntigravityAuthPath(home string) string {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
}

// AntigravityAccount 读取 agy 本地 OAuth 凭据里记录的账号邮箱；无文件或解析失败时返回空。
func AntigravityAccount(home string) string {
	path := AntigravityAuthPath(home)
	if path == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return ""
	}
	var auth struct {
		Email string `json:"id_token_email"`
	}
	if json.Unmarshal(b, &auth) != nil {
		return ""
	}
	return strings.TrimSpace(auth.Email)
}

// FetchAntigravity 用 agy 自己的账号和配额查询。临时目录避免加载当前项目的配置。
func FetchAntigravity(ctx context.Context, executable string, env []string, now time.Time) (Usage, error) {
	out, err := runAntigravityQuery(ctx, executable, env, "/usage")
	if err != nil {
		return Usage{}, err
	}
	return parseAntigravityUsage(out, now)
}

func runAntigravityQuery(ctx context.Context, executable string, env []string, query string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "posse-agy-usage-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	cmd := exec.CommandContext(ctx, executable, "--settings", `{"disableSlashCommands":false}`, "-p", query, "--output-format", "json", "--print-timeout", "10s")
	cmd.Dir, cmd.Env = dir, env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("agy %s: %w", query, err)
	}
	return out, nil
}

// FetchAntigravityCredits 读取原生 /credits。nil 且无错误表示 agy 明确没有可用的积分数据。
func FetchAntigravityCredits(ctx context.Context, executable string, env []string, now time.Time) (*AICredits, error) {
	out, queryErr := runAntigravityQuery(ctx, executable, env, "/credits")
	var data struct {
		Status  string `json:"status"`
		Turns   *int   `json:"num_turns"`
		Error   string `json:"error"`
		Command struct {
			Name string `json:"name"`
			Data struct {
				Remaining *int64 `json:"remaining_credits"`
			} `json:"data"`
		} `json:"command"`
	}
	if err := json.Unmarshal(out, &data); err != nil {
		if queryErr != nil {
			return nil, queryErr
		}
		return nil, fmt.Errorf("agy /credits did not return JSON: %w", err)
	}
	if data.Status == "ERROR" && data.Turns != nil && *data.Turns == 0 &&
		data.Error == "/credits failed: retrieving credits: no credits info found" {
		return nil, nil
	}
	if queryErr != nil {
		return nil, queryErr
	}
	remaining := data.Command.Data.Remaining
	if data.Status != "SUCCESS" || data.Turns == nil || *data.Turns != 0 ||
		data.Command.Name != "credits" || remaining == nil || *remaining < 0 {
		return nil, fmt.Errorf("agy did not return an AI credit balance")
	}
	return &AICredits{Remaining: *remaining, At: now.UnixMilli()}, nil
}

// UpdateAntigravityCredits 只更新余额，额度池可在其间独立刷新。
func (s *Store) UpdateAntigravityCredits(credits *AICredits) {
	s.UpdateAntigravityCreditsFor("", credits)
}

// UpdateAntigravityCreditsFor 按账号核对后更新 AI 积分余额，避免并发切号时把旧账号余额写给新账号。
func (s *Store) UpdateAntigravityCreditsFor(account string, credits *AICredits) {
	account = strings.TrimSpace(account)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f.Off {
		return
	}
	i := slices.IndexFunc(s.f.Usages, func(u Usage) bool { return u.Agent == "antigravity" })
	if i < 0 {
		if credits == nil {
			return
		}
		s.f.Usages = append(s.f.Usages, Usage{Agent: "antigravity", Account: account, UpdatedAt: credits.At})
		slices.SortFunc(s.f.Usages, func(a, b Usage) int { return slices.Index(order, a.Agent) - slices.Index(order, b.Agent) })
		i = slices.IndexFunc(s.f.Usages, func(u Usage) bool { return u.Agent == "antigravity" })
	}
	u := &s.f.Usages[i]
	if accountChanged(u.Account, account) {
		return
	}
	if u.Account == "" && account != "" {
		u.Account = account
	}
	if u.AICredits == nil && credits == nil {
		return
	}
	u.AICredits = credits
	if len(u.Windows) == 0 {
		if credits == nil && u.Plan == "" && u.Account == "" {
			s.f.Usages = slices.Delete(s.f.Usages, i, i+1)
		} else if credits != nil {
			u.UpdatedAt = credits.At
		}
	}
	s.saveLocked()
}

// SyncAntigravityAccount 同步当前活跃的 Antigravity 账号。
// 首次补齐时保留现有读数；账号切换时清空旧账号的套餐、窗口与积分并返回 true，供调用方立即重拉新账号额度。
func (s *Store) SyncAntigravityAccount(account string) bool {
	account = strings.TrimSpace(account)
	if account == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f.Off {
		return false
	}
	i := slices.IndexFunc(s.f.Usages, func(u Usage) bool { return u.Agent == "antigravity" })
	if i < 0 {
		return false
	}
	u := &s.f.Usages[i]
	if u.Account == "" {
		u.Account = account
		s.saveLocked()
		return false
	}
	if strings.EqualFold(u.Account, account) {
		if u.Account != account {
			u.Account = account
			s.saveLocked()
		}
		return false
	}
	*u = Usage{Agent: "antigravity", Account: account}
	s.saveLocked()
	return true
}

type antigravityBucket struct {
	AntigravityStatusQuota
	Name   string `json:"name"`
	ID     string `json:"id"`
	Window string `json:"window"`
}

func parseAntigravityUsage(raw []byte, now time.Time) (Usage, error) {
	var data struct {
		Status  string `json:"status"`
		Turns   *int   `json:"num_turns"`
		Command struct {
			Name string `json:"name"`
			Data struct {
				PlanTier string `json:"plan_tier"`
				Email    string `json:"email"`
				Groups   []struct {
					Name    string              `json:"name"`
					Buckets []antigravityBucket `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return Usage{}, fmt.Errorf("agy /usage did not return JSON: %w", err)
	}
	if data.Status != "SUCCESS" || data.Turns == nil || *data.Turns != 0 || data.Command.Name != "usage" {
		return Usage{}, fmt.Errorf("agy did not return a quota reading")
	}
	u := Usage{
		Agent:     "antigravity",
		Plan:      strings.TrimSpace(data.Command.Data.PlanTier),
		Account:   strings.TrimSpace(data.Command.Data.Email),
		UpdatedAt: now.UnixMilli(),
	}
	for _, group := range data.Command.Data.Groups {
		counts := make(map[int]int)
		for _, b := range group.Buckets {
			if b.hasFraction() {
				counts[antigravityMinutes(b.Window)]++
			}
		}
		for _, b := range group.Buckets {
			if !b.hasFraction() {
				continue
			}
			minutes := antigravityMinutes(b.Window)
			name := strings.TrimSpace(group.Name)
			if name == "" {
				name = strings.TrimSpace(b.Name)
			} else if counts[minutes] > 1 && b.Name != "" {
				name += " / " + b.Name
			}
			if name == "" {
				name = b.ID
			}
			if name == "" {
				continue
			}
			w := Window{QuotaID: b.ID, Name: name, Minutes: minutes, Percent: (1 - *b.Remaining) * 100}
			if reset, err := time.Parse(time.RFC3339Nano, b.Reset); err == nil && reset.UnixMilli() > 0 {
				w.ResetsAt = reset.UnixMilli()
			}
			u.Windows = append(u.Windows, w)
		}
	}
	if len(u.Windows) == 0 {
		return Usage{}, fmt.Errorf("agy did not return any percentage quotas")
	}
	return u, nil
}

type AntigravityStatusQuota struct {
	Remaining *float64 `json:"remaining_fraction"`
	Reset     string   `json:"reset_time"`
	Disabled  bool     `json:"disabled"`
}

// UpdateAntigravityStatusQuota 把状态栏读数合并到 /usage 确认过的额度池。
func (s *Store) UpdateAntigravityStatusQuota(quota map[string]AntigravityStatusQuota, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.f.Usages, func(u Usage) bool { return u.Agent == "antigravity" })
	if i < 0 || s.f.Off {
		return false
	}
	u := s.f.Usages[i]
	if u.UpdatedAt > now.UnixMilli() {
		return false
	}
	windows := slices.Clone(u.Windows)
	for j, w := range windows {
		q, ok := quota[w.QuotaID]
		if !ok || w.QuotaID == "" || !q.hasFraction() {
			continue
		}
		reset, err := time.Parse(time.RFC3339Nano, q.Reset)
		ms := reset.UnixMilli()
		percent := (1 - *q.Remaining) * 100
		// 多个 agy 终端各有配置缓存，同一个计费窗口内旧读数不能把消耗往回拨。
		if err != nil || ms <= now.UnixMilli() || ms < w.ResetsAt || ms == w.ResetsAt && percent < w.Percent {
			continue
		}
		windows[j].ResetsAt, windows[j].Percent = ms, percent
	}
	if slices.Equal(windows, u.Windows) {
		return false
	}
	u.Windows, u.UpdatedAt = windows, now.UnixMilli()
	s.f.Usages[i] = u
	s.saveLocked()
	return true
}

// UpdateAntigravityStatusPlan 把状态栏上报的订阅档位（plan_tier）记到 Antigravity 套餐名中，供桌面与手机展示。
func (s *Store) UpdateAntigravityStatusPlan(plan string, now time.Time) bool {
	plan = strings.TrimSpace(plan)
	if plan == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f.Off {
		return false
	}
	i := slices.IndexFunc(s.f.Usages, func(u Usage) bool { return u.Agent == "antigravity" })
	if i < 0 {
		s.f.Usages = append(s.f.Usages, Usage{Agent: "antigravity", Plan: plan})
		slices.SortFunc(s.f.Usages, func(a, b Usage) int { return slices.Index(order, a.Agent) - slices.Index(order, b.Agent) })
		s.saveLocked()
		return true
	}
	if s.f.Usages[i].UpdatedAt > now.UnixMilli() || s.f.Usages[i].Plan == plan {
		return false
	}
	s.f.Usages[i].Plan = plan
	s.saveLocked()
	return true
}

func (q AntigravityStatusQuota) hasFraction() bool {
	return !q.Disabled && q.Remaining != nil && *q.Remaining >= 0 && *q.Remaining <= 1
}

func antigravityMinutes(window string) int {
	switch window {
	case "five_hours", "five_hour", "5h":
		return 5 * 60
	case "daily":
		return 24 * 60
	case "weekly":
		return 7 * 24 * 60
	case "monthly":
		return 30 * 24 * 60
	}
	return 0
}
