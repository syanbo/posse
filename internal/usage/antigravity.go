package usage

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	u, _, err := FetchAntigravityAccount(ctx, executable, env, now)
	return u, err
}

// FetchAntigravityAccount 查询 /usage，并在失败时也返回 agy 日志中已确认的当前认证账号，避免后续流程误判切号。
func FetchAntigravityAccount(ctx context.Context, executable string, env []string, now time.Time) (Usage, string, error) {
	out, logAccount, err := runAntigravityQuery(ctx, executable, env, "/usage")
	if err != nil {
		return Usage{}, logAccount, err
	}
	u, err := parseAntigravityUsage(out, now)
	if err != nil {
		return Usage{}, logAccount, err
	}
	u.Account = cmp.Or(u.Account, logAccount)
	return u, cmp.Or(u.Account, logAccount), nil
}

func runAntigravityQuery(ctx context.Context, executable string, env []string, query string) ([]byte, string, error) {
	dir, err := os.MkdirTemp("", "posse-agy-usage-")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(dir)
	logPath := filepath.Join(dir, "agy.log")
	// 保持前 8 个参数顺序不变，--log-file 放末尾以拿到本次实际认证生效的账号与失败诊断。
	cmd := exec.CommandContext(ctx, executable,
		"--settings", `{"disableSlashCommands":false}`,
		"-p", query,
		"--output-format", "json",
		"--print-timeout", "25s",
		"--log-file", logPath,
	)
	cmd.Dir, cmd.Env = dir, env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	logBytes := readFileLimited(logPath, 2<<20)
	account := parseAntigravityLogAccount(logBytes)
	out := stdout.Bytes()
	if runErr != nil {
		if detail := antigravityQueryErrorDetail(out, stderr.Bytes(), logBytes); detail != "" {
			return out, account, fmt.Errorf("agy %s: %w (%s)", query, runErr, detail)
		}
		return out, account, fmt.Errorf("agy %s: %w", query, runErr)
	}
	return out, account, nil
}

func readFileLimited(path string, limit int64) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() <= limit {
		b, _ := io.ReadAll(io.LimitReader(f, limit))
		return b
	}
	// 超大日志时取头段（含启动认证邮箱）与尾段（含最终退出报错），避免漏掉末尾错误行。
	headLen := limit / 4
	tailLen := limit - headLen
	head, _ := io.ReadAll(io.LimitReader(f, headLen))
	if _, err := f.Seek(fi.Size()-tailLen, io.SeekStart); err != nil {
		return head
	}
	tail, _ := io.ReadAll(io.LimitReader(f, tailLen))
	out := make([]byte, 0, len(head)+1+len(tail))
	out = append(out, head...)
	out = append(out, '\n')
	out = append(out, tail...)
	return out
}

// parseAntigravityLogAccount 从 agy 运行日志里提取本次实际认证生效的账号邮箱。
// agy 走 ChainedAuth（macOS 上优先系统钥匙串），只读 antigravity-oauth-token 会与切号工具脱节。
func parseAntigravityLogAccount(logBytes []byte) string {
	var email string
	for _, raw := range strings.Split(string(logBytes), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if _, after, ok := strings.Cut(line, "applyAuthResult: email="); ok {
			cand, _, _ := strings.Cut(after, ",")
			if cand = cleanAntigravityEmail(cand); cand != "" {
				email = cand
			}
			continue
		}
		if _, after, ok := strings.Cut(line, "OAuth: authenticated successfully as "); ok {
			if cand := cleanAntigravityEmail(after); cand != "" {
				email = cand
			}
		}
	}
	return email
}

func cleanAntigravityEmail(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	cand := strings.Trim(fields[0], ",;\"'")
	if !strings.Contains(cand, "@") {
		return ""
	}
	return cand
}

func antigravityQueryErrorDetail(stdout, stderr, logBytes []byte) string {
	var payload struct {
		Error string `json:"error"`
	}
	if len(stdout) > 0 && json.Unmarshal(stdout, &payload) == nil {
		if s := compactErrorLine(payload.Error); s != "" {
			return s
		}
	}
	if s := lastNonEmptyErrorLine(stderr); s != "" {
		return s
	}
	for _, raw := range slices.Backward(strings.Split(string(logBytes), "\n")) {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		// glog 错误行以 E<MMDD> 开头，跳过未认证前启动阶段的常规噪声，取最后一条真实报错。
		if strings.HasPrefix(line, "E") && len(line) > 1 && line[1] >= '0' && line[1] <= '9' {
			if _, msg, ok := strings.Cut(line, "] "); ok {
				if s := compactErrorLine(msg); s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func lastNonEmptyErrorLine(b []byte) string {
	for _, raw := range slices.Backward(strings.Split(string(b), "\n")) {
		if s := compactErrorLine(raw); s != "" {
			return s
		}
	}
	return ""
}

var (
	reBearerToken = regexp.MustCompile(`(?i)\bBearer\s+\S+`)
	reGoogleToken = regexp.MustCompile(`\b(?:ya29\.[A-Za-z0-9._-]+|1//[A-Za-z0-9._-]+)`)
	reQuerySecret = regexp.MustCompile(`(?i)\b(access_token|refresh_token|client_secret|id_token)=[^&\s"']+`)
)

func redactSensitiveError(s string) string {
	s = reBearerToken.ReplaceAllString(s, "Bearer [REDACTED]")
	s = reGoogleToken.ReplaceAllString(s, "[REDACTED]")
	s = reQuerySecret.ReplaceAllString(s, "$1=[REDACTED]")
	return s
}

func compactErrorLine(s string) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if s == "" {
		return ""
	}
	s = redactSensitiveError(s)
	runes := []rune(s)
	if len(runes) > 200 {
		return string(runes[:200]) + "..."
	}
	return s
}

// FetchAntigravityCredits 读取原生 /credits。nil 且无错误表示 agy 明确没有可用的积分数据。
func FetchAntigravityCredits(ctx context.Context, executable string, env []string, now time.Time) (*AICredits, error) {
	credits, _, err := FetchAntigravityCreditsAccount(ctx, executable, env, now)
	return credits, err
}

// FetchAntigravityCreditsAccount 读取原生 /credits 并返回本次查询实际认证的账号邮箱。
func FetchAntigravityCreditsAccount(ctx context.Context, executable string, env []string, now time.Time) (*AICredits, string, error) {
	out, logAccount, queryErr := runAntigravityQuery(ctx, executable, env, "/credits")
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
			return nil, logAccount, queryErr
		}
		return nil, logAccount, fmt.Errorf("agy /credits did not return JSON: %w", err)
	}
	if data.Status == "ERROR" && data.Turns != nil && *data.Turns == 0 &&
		data.Error == "/credits failed: retrieving credits: no credits info found" {
		return nil, logAccount, nil
	}
	if queryErr != nil {
		return nil, logAccount, queryErr
	}
	remaining := data.Command.Data.Remaining
	if data.Status != "SUCCESS" || data.Turns == nil || *data.Turns != 0 ||
		data.Command.Name != "credits" || remaining == nil || *remaining < 0 {
		return nil, logAccount, fmt.Errorf("agy did not return an AI credit balance")
	}
	return &AICredits{Remaining: *remaining, At: now.UnixMilli()}, logAccount, nil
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
