package lark

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// TeamProfileSnippetKind 标识管理员分享给团队成员的纯 User 应用配置片段（严禁包含 App Secret）。
const TeamProfileSnippetKind = "posse-lark-profile-v1"

// RequiredUserScopes 是 Posse 个人飞书分身（--as user）正常拉取会话、消息、附件、成员与发消息所需的全部 User Scope 单一来源。
var RequiredUserScopes = []string{
	"offline_access",
	"im:chat:read",
	"im:chat.members:read",
	"im:message",
	"im:message:readonly",
	"im:message.group_msg:get_as_user",
	"im:message.p2p_msg:get_as_user",
	"im:message.send_as_user",
	"im:resource",
	"im:message.reactions:write_only",
}

// TeamProfileSnippet 是团队共享纯 User 应用的可粘贴导入片段，不含任何密钥。
type TeamProfileSnippet struct {
	Kind        string `json:"kind"`
	ProfileName string `json:"profileName"`
	DisplayName string `json:"displayName,omitempty"`
	AppID       string `json:"appId"`
	Brand       string `json:"brand,omitempty"`    // feishu | lark
	Identity    string `json:"identity,omitempty"` // user | bot
}

// SetupProfileReport 汇报单个 lark-cli profile 的账号、token 及必需 User Scope 检查结果。
type SetupProfileReport struct {
	ProfileInfo
	OwnerOpenID   string   `json:"ownerOpenId,omitempty"`
	UserScopesOK  bool     `json:"userScopesOk"`
	GrantedScopes []string `json:"grantedScopes,omitempty"`
	MissingScopes []string `json:"missingScopes,omitempty"`
	ScopeCheckErr string   `json:"scopeCheckErr,omitempty"`
}

// SetupDoctorResult 是 lark.setup.doctor 的一次性环境体检结果。
type SetupDoctorResult struct {
	NodeReady          bool                 `json:"nodeReady"`
	NodePath           string               `json:"nodePath,omitempty"`
	NodeVersion        string               `json:"nodeVersion,omitempty"`
	LarkCLIReady       bool                 `json:"larkCliReady"`
	LarkCLIPath        string               `json:"larkCliPath,omitempty"`
	LarkCLIVersion     string               `json:"larkCliVersion,omitempty"`
	Profiles           []SetupProfileReport `json:"profiles,omitempty"`
	ProfilesErr        string               `json:"profilesErr,omitempty"`
	StyleStatus        StyleStatus          `json:"styleStatus"`
	RequiredUserScopes []string             `json:"requiredUserScopes"`
}

// ImportProfileParams 描述向本机 lark-cli 追加或轮换一个命名 profile 的请求。
type ImportProfileParams struct {
	ProfileName       string `json:"profileName"`
	AppID             string `json:"appId"`
	AppSecret         string `json:"appSecret"`
	Brand             string `json:"brand,omitempty"` // feishu | lark（默认 feishu）
	Mode              string `json:"mode,omitempty"`  // add（默认）| rotate
	StrictProfileUser bool   `json:"strictProfileUser,omitempty"`
}

// ImportProfileResult 返回导入/轮换 profile 后的结果。
type ImportProfileResult struct {
	ProfileName   string `json:"profileName"`
	AppID         string `json:"appId"`
	Brand         string `json:"brand"`
	Reused        bool   `json:"reused,omitempty"`
	Rotated       bool   `json:"rotated,omitempty"`
	StrictApplied bool   `json:"strictApplied,omitempty"`
}

// AuthStartResult 返回 split-flow 设备码授权初始载荷（用于打开浏览器与画二维码）。
type AuthStartResult struct {
	Profile          string   `json:"profile"`
	VerificationURL  string   `json:"verificationUrl"`
	UserCode         string   `json:"userCode,omitempty"`
	DeviceCode       string   `json:"deviceCode"`
	ExpiresIn        int      `json:"expiresIn,omitempty"`
	Interval         int      `json:"interval,omitempty"`
	RequestedScopes  []string `json:"requestedScopes,omitempty"`
	MissingAppScopes []string `json:"missingAppScopes,omitempty"`
}

// AuthCompleteResult 返回设备码授权完成后的身份与 Scope 核验结果。
type AuthCompleteResult struct {
	OK                 bool     `json:"ok"`
	Profile            string   `json:"profile"`
	OwnerOpenID        string   `json:"ownerOpenId,omitempty"`
	RefreshTokenIssued bool     `json:"refreshTokenIssued"`
	GrantedScopes      []string `json:"grantedScopes,omitempty"`
	MissingScopes      []string `json:"missingScopes,omitempty"`
	ScopeCheckErr      string   `json:"scopeCheckErr,omitempty"`
}

// SetupClient 抽象引导阶段所需的本机 lark-cli 操作，方便单测注入假实现而不触碰真实钥匙串。
type SetupClient interface {
	InspectCLI(ctx context.Context) (path, version string, ready bool)
	AppUserScopes(ctx context.Context, profile string) ([]string, error)
	CheckUserScopes(ctx context.Context, profile string, scopes []string) (granted, missing []string, err error)
	ImportProfile(ctx context.Context, p ImportProfileParams) (ImportProfileResult, error)
	StartUserAuth(ctx context.Context, profile string, scopes []string) (AuthStartResult, error)
	CompleteUserAuth(ctx context.Context, profile, deviceCode string) (AuthCompleteResult, error)
}

// ownerOpenIDForBot 返回该连接所属飞书应用命名空间下的主人 open_id：
// 优先取连接自身持久化的 OwnerOpenID，其次取按 profile 探测的运行期缓存，最后仅在全局 ID 未归属其他 profile 时兼容回落。
func (g *Gateway) ownerOpenIDForBot(bot BotConfig) string {
	if id := strings.TrimSpace(bot.OwnerOpenID); id != "" {
		return id
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if prof := strings.TrimSpace(bot.Profile); prof != "" && g.profileOwners != nil {
		if id := strings.TrimSpace(g.profileOwners[prof]); id != "" {
			return id
		}
	}
	return g.cfg.OwnerOpenIDForBot(bot)
}

// NotifyProfileReauthed 在 profile 完成重新授权或轮换 App Secret 后，立即清除退避态并唤醒对应的个人分身轮询器。
func (g *Gateway) NotifyProfileReauthed(profile string) {
	profile = strings.TrimSpace(profile)
	if profile == "" {
		return
	}
	g.mu.Lock()
	var targets []*botRunner
	for _, r := range g.runners {
		targets = append(targets, r)
	}
	g.mu.Unlock()
	for _, r := range targets {
		r.mu.Lock()
		match := r.cfg.IsUserMode() && strings.TrimSpace(r.cfg.Profile) == profile
		if match {
			r.needsReauth = false
			r.authFailStreak = 0
			r.nextRetryAt = time.Time{}
			r.lastErr = ""
			wake := r.reauthWake
			r.mu.Unlock()
			if wake != nil {
				select {
				case wake <- struct{}{}:
				default:
				}
			}
			continue
		}
		r.mu.Unlock()
	}
}

type userCardSender interface {
	SendCardToUser(ctx context.Context, profile, userOpenID, cardJSON string) (string, error)
}

// SendTestCard 由正在运行的 Bot 长连接网关向本连接主人发送一张交互测试卡，验证 card.action.trigger 回调闭环，
// 不另起短时 event consume 探针，避免与在跑网关抢占飞书长连接事件。
func (g *Gateway) SendTestCard(ctx context.Context, botID string) (string, error) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return "", errors.New("bot ID is required")
	}
	g.mu.Lock()
	var cfgBot *BotConfig
	for i := range g.cfg.Bots {
		if g.cfg.Bots[i].ID == botID {
			b := g.cfg.Bots[i]
			cfgBot = &b
			break
		}
	}
	r := g.runners[botID]
	g.mu.Unlock()
	if cfgBot != nil && cfgBot.IsUserMode() {
		return "", errors.New("test card verification is only supported for Bot mode")
	}
	if r == nil {
		return "", errors.New("bot gateway is not running; enable and save the connection first")
	}
	r.mu.Lock()
	bot := r.cfg
	msgReady, cardReady := r.msgReady, r.cardReady
	r.mu.Unlock()
	if bot.IsUserMode() {
		return "", errors.New("test card verification is only supported for Bot mode")
	}
	if !msgReady || !cardReady {
		return "", errors.New("bot long connection is not ready yet; wait for message and card streams to connect")
	}
	owner := g.ownerOpenIDForBot(bot)
	if owner == "" {
		return "", errors.New("owner open_id is not resolved for this bot profile")
	}
	sender, ok := g.client.(userCardSender)
	if !ok {
		return "", errors.New("lark client does not support sending direct user test cards")
	}
	card := BuildTestVerifyCard(bot.ID, bot.Name, false)
	msgID, err := sender.SendCardToUser(ctx, bot.Profile, owner, card)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	r.testCardSentAt = g.now()
	r.testCardVerified = false
	r.testCardMsgID = msgID
	r.mu.Unlock()
	return msgID, nil
}

func (g *Gateway) markTestCardVerified(botID string) {
	g.mu.Lock()
	r := g.runners[strings.TrimSpace(botID)]
	g.mu.Unlock()
	if r == nil {
		return
	}
	r.mu.Lock()
	r.testCardVerified = true
	r.mu.Unlock()
}

// ScrubSecret 从任意错误或日志文本中擦除 App Secret，避免密钥经 stderr/lastErr 泄露到日志或界面。
func ScrubSecret(text, secret string) string {
	if secret == "" || text == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, "[REDACTED]")
}

// ValidateProfileName 校验 lark-cli profile 名称，防参数注入与非法路径字符。
func ValidateProfileName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("profile name is required")
	}
	if len(name) > 64 {
		return errors.New("profile name is too long")
	}
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("invalid profile name %q", name)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return fmt.Errorf("invalid profile name %q", name)
		}
	}
	return nil
}

// ValidateAppID 校验飞书 App ID 格式，防止前导短横线被误解析为命令行参数。
func ValidateAppID(appID string) error {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return errors.New("app ID is required")
	}
	if len(appID) > 128 || strings.HasPrefix(appID, "-") || strings.ContainsAny(appID, " \t\r\n/\\") {
		return fmt.Errorf("invalid app ID %q", appID)
	}
	return nil
}

// NormalizeBrand 规范化飞书/Lark 品牌参数，默认 feishu。
func NormalizeBrand(brand string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(brand)) {
	case "", "feishu":
		return "feishu", nil
	case "lark":
		return "lark", nil
	default:
		return "", fmt.Errorf("invalid brand %q (feishu|lark)", brand)
	}
}

// ParseTeamProfileSnippet 解析团队共享纯 User 应用配置片段，并拒绝携带密钥字段的非法片段。
func ParseTeamProfileSnippet(raw string) (TeamProfileSnippet, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return TeamProfileSnippet{}, errors.New("team profile snippet is empty")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return TeamProfileSnippet{}, errors.New("invalid team profile snippet JSON")
	}
	for k := range fields {
		low := strings.ToLower(strings.TrimSpace(k))
		if low == "appsecret" || low == "app_secret" || low == "secret" || low == "client_secret" {
			return TeamProfileSnippet{}, errors.New("team profile snippet must not contain an app secret")
		}
	}
	var s TeamProfileSnippet
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return TeamProfileSnippet{}, errors.New("invalid team profile snippet JSON")
	}
	if strings.TrimSpace(s.Kind) != "" && strings.TrimSpace(s.Kind) != TeamProfileSnippetKind {
		return TeamProfileSnippet{}, fmt.Errorf("unsupported team profile snippet kind %q", s.Kind)
	}
	s.Kind = TeamProfileSnippetKind
	s.AppID = strings.TrimSpace(s.AppID)
	if err := ValidateAppID(s.AppID); err != nil {
		return TeamProfileSnippet{}, err
	}
	s.ProfileName = strings.TrimSpace(s.ProfileName)
	if s.ProfileName == "" {
		s.ProfileName = s.AppID
	}
	if err := ValidateProfileName(s.ProfileName); err != nil {
		return TeamProfileSnippet{}, err
	}
	brand, err := NormalizeBrand(s.Brand)
	if err != nil {
		return TeamProfileSnippet{}, err
	}
	s.Brand = brand
	if err := ValidateIdentityMode(s.Identity); err != nil {
		return TeamProfileSnippet{}, err
	}
	s.DisplayName = strings.TrimSpace(s.DisplayName)
	return s, nil
}

// extractJSONObject 从带有前导或尾部提示文本（如 "Querying app scopes..."）的命令输出中提取首个合法 JSON 对象。
func extractJSONObject(raw []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("empty JSON output")
	}
	for off := 0; off < len(trimmed); {
		idx := bytes.IndexByte(trimmed[off:], '{')
		if idx < 0 {
			break
		}
		pos := off + idx
		dec := json.NewDecoder(bytes.NewReader(trimmed[pos:]))
		var obj json.RawMessage
		if err := dec.Decode(&obj); err == nil && len(obj) > 0 && obj[0] == '{' {
			return obj, nil
		}
		off = pos + 1
	}
	return nil, errors.New("no JSON object found in output")
}

// IsUserAuthError 判断个人分身轮询或身份查询报错是否属于需要重新 OAuth 授权或更新 App Secret 的凭证失效错误。
func IsUserAuthError(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	for _, marker := range []string{
		"need_user_authorization",
		"invalid_grant",
		"token expired",
		"access_token expired",
		"refresh_token",
		"not logged in",
		"unauthorized",
		"re-login",
		"auth login",
		"99991668",
		"99991677",
		"99991663",
		`"code":20004`,
		`"code": 20004`,
		"code=20004",
		"code: 20004",
		"code 20004",
		`"code":20005`,
		`"code": 20005`,
		"code=20005",
		"code: 20005",
		"code 20005",
		"invalid app_secret",
		"app_secret",
		"unable to resolve feishu user open_id",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

// InspectNode 检查本机 Node.js 可执行文件与版本（非强制，缺失时用户仍可选独立二进制安装 lark-cli）。
func InspectNode(ctx context.Context) (path, version string, ready bool) {
	candidates := []string{}
	if p, err := exec.LookPath("node"); err == nil {
		candidates = append(candidates, p)
	}
	candidates = append(candidates, "/opt/homebrew/bin/node", "/usr/local/bin/node")
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if matches, err := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "*", "bin", "node")); err == nil {
			for i := len(matches) - 1; i >= 0; i-- {
				candidates = append(candidates, matches[i])
			}
		}
	}
	for _, p := range candidates {
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			continue
		}
		path = p
		break
	}
	if path == "" {
		return "", "", false
	}
	vctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(vctx, path, "-v")
	out, err := cmd.Output()
	if err != nil {
		return path, "", true
	}
	return path, strings.TrimSpace(string(out)), true
}

// InspectCLI 探测本机 lark-cli 路径与版本。
func (c *CLIClient) InspectCLI(ctx context.Context) (path, version string, ready bool) {
	bin, err := c.binary()
	if err != nil {
		return "", "", false
	}
	vctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	out, err := c.run(vctx, "", "", nil, "--version")
	if err != nil {
		return bin, "", true
	}
	line := strings.TrimSpace(string(out))
	if nl := strings.IndexByte(line, '\n'); nl >= 0 {
		line = strings.TrimSpace(line[:nl])
	}
	return bin, line, true
}

// AppUserScopes 查询指定 profile 对应飞书应用已开通的全部 user 身份权限，供精准 --scope 取交集。
// 同时兼容 lark-cli 不同版本的 user_scopes 与 userScopes 字段名。
func (c *CLIClient) AppUserScopes(ctx context.Context, profile string) ([]string, error) {
	out, err := c.run(ctx, profile, "", nil, "auth", "scopes", "--json")
	if err != nil {
		return nil, err
	}
	obj, err := extractJSONObject(out)
	if err != nil {
		return nil, fmt.Errorf("parse lark-cli auth scopes: %w", err)
	}
	type scopeBag struct {
		UserScopesCamel []string `json:"userScopes"`
		UserScopesSnake []string `json:"user_scopes"`
		Scopes          []string `json:"scopes"`
	}
	var env struct {
		scopeBag
		Data scopeBag `json:"data"`
	}
	if err := json.Unmarshal(obj, &env); err != nil {
		return nil, fmt.Errorf("parse lark-cli auth scopes: %w", err)
	}
	for _, list := range [][]string{
		env.UserScopesSnake, env.UserScopesCamel,
		env.Data.UserScopesSnake, env.Data.UserScopesCamel,
		env.Scopes, env.Data.Scopes,
	} {
		if len(list) > 0 {
			return cleanIDs(list), nil
		}
	}
	return nil, nil
}

// CheckUserScopes 校验指定 profile 当前 user token 是否具备目标 scope 集合。
// 同时兼容 granted_scopes/missing_scopes 与 granted/missing 字段，以及非零退出时 stderr JSON 错误信封中的 missing_scopes。
func (c *CLIClient) CheckUserScopes(ctx context.Context, profile string, scopes []string) (granted, missing []string, err error) {
	want := cleanIDs(scopes)
	if len(want) == 0 {
		want = append([]string(nil), RequiredUserScopes...)
	}
	out, runErr := c.run(ctx, profile, "", nil, "auth", "check", "--scope", strings.Join(want, " "), "--json")

	parseCheckJSON := func(raw []byte) ([]string, []string, bool) {
		obj, jerr := extractJSONObject(raw)
		if jerr != nil {
			return nil, nil, false
		}
		type checkBag struct {
			Granted      []string `json:"granted"`
			GrantedSnake []string `json:"granted_scopes"`
			Missing      []string `json:"missing"`
			MissingSnake []string `json:"missing_scopes"`
		}
		var res struct {
			OK *bool `json:"ok"`
			checkBag
			Data  checkBag `json:"data"`
			Error checkBag `json:"error"`
		}
		if json.Unmarshal(obj, &res) != nil {
			return nil, nil, false
		}
		g := firstNonEmptySlice(res.GrantedSnake, res.Granted, res.Data.GrantedSnake, res.Data.Granted, res.Error.GrantedSnake, res.Error.Granted)
		m := firstNonEmptySlice(res.MissingSnake, res.Missing, res.Data.MissingSnake, res.Data.Missing, res.Error.MissingSnake, res.Error.Missing)
		if len(g) > 0 || len(m) > 0 {
			return cleanIDs(g), cleanIDs(m), true
		}
		if res.OK != nil && *res.OK && runErr == nil {
			// CLI 返回 ok=true 但省略 granted 列表时，视为请求的 want 均已授予。
			return append([]string(nil), want...), nil, true
		}
		return nil, nil, false
	}

	if g, m, ok := parseCheckJSON(out); ok {
		return g, m, nil
	}
	if runErr != nil {
		if g, m, ok := parseCheckJSON([]byte(runErr.Error())); ok {
			return g, m, nil
		}
		return nil, nil, runErr
	}
	return nil, nil, errors.New("parse lark-cli auth check: empty response")
}

func firstNonEmptySlice(lists ...[]string) []string {
	for _, s := range lists {
		if len(s) > 0 {
			return s
		}
	}
	return nil
}

// ImportProfile 通过 stdin 安全写入本机 lark-cli profile：
// 首次导入使用 `profile add --name`（不带 --use，不覆盖已有 profile），轮换使用 `config init --name`；
// 启用 strict-mode 仅限单 profile 级（严禁 --global）。
func (c *CLIClient) ImportProfile(ctx context.Context, p ImportProfileParams) (ImportProfileResult, error) {
	mode := strings.ToLower(strings.TrimSpace(p.Mode))
	if mode == "" {
		mode = "add"
	}
	if mode != "add" && mode != "rotate" {
		return ImportProfileResult{}, fmt.Errorf("invalid import mode %q (add|rotate)", p.Mode)
	}
	if err := ValidateAppID(p.AppID); err != nil {
		return ImportProfileResult{}, err
	}
	appID := strings.TrimSpace(p.AppID)
	profileName := strings.TrimSpace(p.ProfileName)
	if profileName == "" {
		profileName = appID
	}
	if err := ValidateProfileName(profileName); err != nil {
		return ImportProfileResult{}, err
	}
	brand, err := NormalizeBrand(p.Brand)
	if err != nil {
		return ImportProfileResult{}, err
	}
	secret := strings.TrimSpace(p.AppSecret)
	if strings.ContainsAny(secret, "\r\n\x00") {
		return ImportProfileResult{}, errors.New("app secret must not contain control characters")
	}

	// 导入前先查重：按 AppID 匹配已有 profile，避免静默覆盖或产生重复配置。
	existing, listErr := c.Profiles(ctx)
	var sameApp, sameName *ProfileInfo
	if listErr == nil {
		for i := range existing {
			if strings.TrimSpace(existing[i].AppID) == appID {
				sameApp = &existing[i]
			}
			if strings.TrimSpace(existing[i].Name) == profileName {
				sameName = &existing[i]
			}
		}
	}

	res := ImportProfileResult{
		ProfileName: profileName,
		AppID:       appID,
		Brand:       brand,
	}

	if mode == "add" {
		if sameApp != nil && secret == "" {
			res.ProfileName = sameApp.Name
			res.Reused = true
		} else if sameApp != nil && secret != "" {
			// 用户显式提交了新密钥（如修正首次填错的 Secret），原地更新该已有 profile 而非静默丢弃。
			res.ProfileName = sameApp.Name
			stdinPayload := []byte(secret + "\n")
			defer clear(stdinPayload)
			_, runErr := c.run(ctx, "", "", stdinPayload,
				"config", "init",
				"--name", sameApp.Name,
				"--app-id", appID,
				"--app-secret-stdin",
				"--brand", brand,
				"--lang", "zh",
			)
			if runErr != nil {
				return ImportProfileResult{}, errors.New(ScrubSecret(runErr.Error(), secret))
			}
			res.Rotated = true
		} else {
			if sameName != nil && strings.TrimSpace(sameName.AppID) != "" && strings.TrimSpace(sameName.AppID) != appID {
				return ImportProfileResult{}, fmt.Errorf("profile %q already exists for a different app (%s)", profileName, sameName.AppID)
			}
			if secret == "" {
				return ImportProfileResult{}, errors.New("app secret is required")
			}
			stdinPayload := []byte(secret + "\n")
			defer clear(stdinPayload)
			_, runErr := c.run(ctx, "", "", stdinPayload,
				"profile", "add",
				"--name", profileName,
				"--app-id", appID,
				"--app-secret-stdin",
				"--brand", brand,
				"--lang", "zh",
			)
			if runErr != nil {
				return ImportProfileResult{}, errors.New(ScrubSecret(runErr.Error(), secret))
			}
		}
	} else {
		if secret == "" {
			return ImportProfileResult{}, errors.New("app secret is required")
		}
		if sameName == nil && sameApp != nil {
			profileName = sameApp.Name
			res.ProfileName = profileName
		}
		stdinPayload := []byte(secret + "\n")
		defer clear(stdinPayload)
		_, runErr := c.run(ctx, "", "", stdinPayload,
			"config", "init",
			"--name", profileName,
			"--app-id", appID,
			"--app-secret-stdin",
			"--brand", brand,
			"--lang", "zh",
		)
		if runErr != nil {
			return ImportProfileResult{}, errors.New(ScrubSecret(runErr.Error(), secret))
		}
		res.Rotated = true
	}

	if p.StrictProfileUser {
		if _, serr := c.run(ctx, res.ProfileName, "", nil, "config", "strict-mode", "user"); serr != nil {
			return ImportProfileResult{}, fmt.Errorf("apply profile strict-mode user: %s", ScrubSecret(serr.Error(), secret))
		}
		res.StrictApplied = true
	}
	return res, nil
}

// StartUserAuth 启动精准 --scope 的 split-flow OAuth 设备码授权，避免使用 --domain all。
func (c *CLIClient) StartUserAuth(ctx context.Context, profile string, scopes []string) (AuthStartResult, error) {
	if err := ValidateProfileName(profile); err != nil {
		return AuthStartResult{}, err
	}
	want := cleanIDs(scopes)
	if len(want) == 0 {
		want = append([]string(nil), RequiredUserScopes...)
	}

	requested := append([]string(nil), want...)
	var missingApp []string
	if appScopes, err := c.AppUserScopes(ctx, profile); err == nil && len(appScopes) > 0 {
		avail := make(map[string]bool, len(appScopes))
		for _, s := range appScopes {
			avail[s] = true
		}
		var inter []string
		for _, s := range want {
			// offline_access 由飞书应用安全设置「刷新 user_access_token」开关控制，未必出现在 auth scopes 列表中，必须始终保留。
			if s == "offline_access" || avail[s] {
				inter = append(inter, s)
			} else {
				missingApp = append(missingApp, s)
			}
		}
		if len(inter) > 0 {
			requested = inter
		}
	}

	out, err := c.run(ctx, profile, "", nil,
		"auth", "login",
		"--scope", strings.Join(requested, " "),
		"--no-wait",
		"--json",
	)
	if err != nil {
		return AuthStartResult{}, err
	}
	obj, err := extractJSONObject(out)
	if err != nil {
		return AuthStartResult{}, fmt.Errorf("parse lark-cli auth login start: %w", err)
	}
	var env struct {
		VerificationURIComplete string `json:"verification_uri_complete"`
		VerificationURL         string `json:"verification_url"`
		VerificationURLCamel    string `json:"verificationUrl"`
		VerificationURI         string `json:"verification_uri"`
		UserCode                string `json:"user_code"`
		UserCodeCamel           string `json:"userCode"`
		DeviceCode              string `json:"device_code"`
		DeviceCodeCamel         string `json:"deviceCode"`
		ExpiresIn               int    `json:"expires_in"`
		ExpiresInCamel          int    `json:"expiresIn"`
		Interval                int    `json:"interval"`
		Data                    struct {
			VerificationURIComplete string `json:"verification_uri_complete"`
			VerificationURL         string `json:"verification_url"`
			VerificationURLCamel    string `json:"verificationUrl"`
			VerificationURI         string `json:"verification_uri"`
			UserCode                string `json:"user_code"`
			UserCodeCamel           string `json:"userCode"`
			DeviceCode              string `json:"device_code"`
			DeviceCodeCamel         string `json:"deviceCode"`
			ExpiresIn               int    `json:"expires_in"`
			ExpiresInCamel          int    `json:"expiresIn"`
			Interval                int    `json:"interval"`
		} `json:"data"`
	}
	if err := json.Unmarshal(obj, &env); err != nil {
		return AuthStartResult{}, fmt.Errorf("parse lark-cli auth login start: %w", err)
	}
	verURL := firstNonEmpty(
		env.VerificationURIComplete, env.VerificationURL, env.VerificationURLCamel, env.VerificationURI,
		env.Data.VerificationURIComplete, env.Data.VerificationURL, env.Data.VerificationURLCamel, env.Data.VerificationURI,
	)
	devCode := firstNonEmpty(env.DeviceCode, env.DeviceCodeCamel, env.Data.DeviceCode, env.Data.DeviceCodeCamel)
	userCode := firstNonEmpty(env.UserCode, env.UserCodeCamel, env.Data.UserCode, env.Data.UserCodeCamel)
	expires := env.ExpiresIn
	if expires == 0 {
		expires = env.ExpiresInCamel
	}
	if expires == 0 {
		expires = env.Data.ExpiresIn
	}
	if expires == 0 {
		expires = env.Data.ExpiresInCamel
	}
	interval := env.Interval
	if interval == 0 {
		interval = env.Data.Interval
	}
	if verURL == "" || devCode == "" {
		return AuthStartResult{}, errors.New("lark-cli auth login did not return verification URL and device code")
	}
	return AuthStartResult{
		Profile:          profile,
		VerificationURL:  verURL,
		UserCode:         userCode,
		DeviceCode:       devCode,
		ExpiresIn:        expires,
		Interval:         interval,
		RequestedScopes:  requested,
		MissingAppScopes: missingApp,
	}, nil
}

// CompleteUserAuth 阻塞等待指定 device_code 完成授权，并在完成后立即探测该 profile 命名空间下的 OwnerOpenID 与必需 Scope。
func (c *CLIClient) CompleteUserAuth(ctx context.Context, profile, deviceCode string) (AuthCompleteResult, error) {
	if err := ValidateProfileName(profile); err != nil {
		return AuthCompleteResult{}, err
	}
	deviceCode = strings.TrimSpace(deviceCode)
	if deviceCode == "" || strings.HasPrefix(deviceCode, "-") || strings.ContainsAny(deviceCode, " \t\r\n") {
		return AuthCompleteResult{}, errors.New("invalid device code")
	}
	out, err := c.run(ctx, profile, "", nil,
		"auth", "login",
		"--device-code", deviceCode,
		"--json",
	)
	if err != nil {
		return AuthCompleteResult{}, err
	}
	res := AuthCompleteResult{
		OK:      true,
		Profile: profile,
	}
	if obj, jerr := extractJSONObject(out); jerr == nil {
		var env struct {
			RefreshTokenIssued      *bool `json:"refresh_token_issued"`
			RefreshTokenIssuedCamel *bool `json:"refreshTokenIssued"`
			Data                    struct {
				RefreshTokenIssued      *bool `json:"refresh_token_issued"`
				RefreshTokenIssuedCamel *bool `json:"refreshTokenIssued"`
			} `json:"data"`
		}
		if json.Unmarshal(obj, &env) == nil {
			for _, p := range []*bool{env.RefreshTokenIssued, env.RefreshTokenIssuedCamel, env.Data.RefreshTokenIssued, env.Data.RefreshTokenIssuedCamel} {
				if p != nil {
					res.RefreshTokenIssued = *p
					break
				}
			}
		}
	}
	// device-code 授权完成后使用独立短超时上下文收尾查询身份与 Scope，避免临近 ExpiresIn 完成时误超时。
	postBase := context.WithoutCancel(ctx)
	octx, ocancel := context.WithTimeout(postBase, 10*time.Second)
	if oid, oerr := c.OwnerOpenID(octx, profile); oerr == nil && oid != "" {
		res.OwnerOpenID = oid
	}
	ocancel()

	sctx, scancel := context.WithTimeout(postBase, 10*time.Second)
	granted, missing, serr := c.CheckUserScopes(sctx, profile, RequiredUserScopes)
	scancel()
	if serr != nil {
		res.ScopeCheckErr = serr.Error()
	} else {
		res.GrantedScopes = granted
		res.MissingScopes = missing
		if !res.RefreshTokenIssued && slices.Contains(granted, "offline_access") {
			res.RefreshTokenIssued = true
		}
	}
	return res, nil
}

// InspectSetupDoctor 执行一次性环境自检：Node、lark-cli、已配置 profile 与必需 User Scope、以及 stop-slop / 口吻文件状态。
func InspectSetupDoctor(ctx context.Context, client Client, targetProfile, stylePath string) SetupDoctorResult {
	res := SetupDoctorResult{
		StyleStatus:        InspectStyleStatus(stylePath),
		RequiredUserScopes: append([]string(nil), RequiredUserScopes...),
	}
	res.NodePath, res.NodeVersion, res.NodeReady = InspectNode(ctx)

	sc, hasSetup := client.(SetupClient)
	if hasSetup {
		res.LarkCLIPath, res.LarkCLIVersion, res.LarkCLIReady = sc.InspectCLI(ctx)
	}
	if client == nil || (hasSetup && !res.LarkCLIReady) {
		return res
	}

	pctx, pcancel := context.WithTimeout(ctx, 6*time.Second)
	profiles, err := client.Profiles(pctx)
	pcancel()
	if err != nil {
		res.ProfilesErr = err.Error()
		return res
	}
	if !hasSetup {
		res.LarkCLIReady = true
	}

	targetProfile = strings.TrimSpace(targetProfile)
	reports := make([]SetupProfileReport, 0, len(profiles))
	for _, prof := range profiles {
		rep := SetupProfileReport{ProfileInfo: prof}
		// 若指定了 targetProfile，仅对该 profile 跑深度 scope/owner 检查；未指定时对所有已登录或最多前 4 个 profile 探测以控制延迟。
		shouldProbe := targetProfile == "" && len(reports) < 4 || prof.Name == targetProfile
		if shouldProbe {
			octx, ocancel := context.WithTimeout(ctx, 4*time.Second)
			if oid, oerr := client.OwnerOpenID(octx, prof.Name); oerr == nil && oid != "" {
				rep.OwnerOpenID = oid
			}
			ocancel()
			if hasSetup {
				sctx, scancel := context.WithTimeout(ctx, 4*time.Second)
				granted, missing, serr := sc.CheckUserScopes(sctx, prof.Name, RequiredUserScopes)
				scancel()
				if serr != nil {
					rep.ScopeCheckErr = serr.Error()
				} else {
					rep.GrantedScopes = granted
					rep.MissingScopes = missing
					rep.UserScopesOK = len(missing) == 0 && len(granted) > 0
				}
			}
		}
		reports = append(reports, rep)
	}
	res.Profiles = reports
	return res
}

// EnsureStyleProfileSkeleton 在口吻文件不存在时创建仅含空章节标题的骨架文件，不写死任何人的个人说话习惯。
// content 为空时使用英文默认章节标题，桌面端可按当前语言传入本地化空章节骨架。
func EnsureStyleProfileSkeleton(customPath, content string) (path string, created bool, err error) {
	path = ResolveStyleProfilePath(customPath)
	if path == "" {
		return "", false, errors.New("unable to resolve style profile path")
	}
	if strings.TrimSpace(content) == "" {
		content = "# Chat Style\n\n## General\n\n## Work Groups\n\n## Direct Messages\n"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return path, false, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return path, false, nil
		}
		return path, false, err
	}
	_, werr := f.WriteString(content)
	cerr := f.Close()
	if werr != nil {
		return path, false, werr
	}
	if cerr != nil {
		return path, false, cerr
	}
	return path, true, nil
}
