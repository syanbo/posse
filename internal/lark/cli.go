package lark

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// MessageEvent 对应 `lark-cli event consume im.message.receive_v1 --as bot` 的扁平输出。
type MessageEvent struct {
	EventID     string           `json:"event_id"`
	MessageID   string           `json:"message_id"`
	ID          string           `json:"id"`
	ChatID      string           `json:"chat_id"`
	ChatType    string           `json:"chat_type"` // p2p | group
	RootID      string           `json:"root_id"`
	ParentID    string           `json:"parent_id"`
	ReplyTo     string           `json:"reply_to"`
	ThreadID    string           `json:"thread_id"`
	SenderID    string           `json:"sender_id"`
	SenderType  string           `json:"sender_type"`
	MessageType string           `json:"message_type"`
	Content     string           `json:"content"`
	CreateTime  string           `json:"create_time"`
	Mentions    []MessageMention `json:"mentions"`
	RawContent  json.RawMessage  `json:"raw_content,omitempty"`
}

func (m MessageEvent) MsgID() string {
	if m.MessageID != "" {
		return m.MessageID
	}
	return m.ID
}

type MessageMention struct {
	Key    string `json:"key"`
	ID     string `json:"id"`
	OpenID string `json:"open_id"`
	Name   string `json:"name"`
}

// BotIdentity 保存当前机器人自身的 OpenID、AppID 与飞书应用显示名，
// 用于在开通全群消息权限的群里精确识别「是否真的 @ 了本机器人」。
type BotIdentity struct {
	BotOpenID  string
	BotAppID   string
	BotAppName string
}

type botIdentityProvider interface {
	BotIdentity(ctx context.Context, profile string) (BotIdentity, error)
}

// FetchedSender 描述飞书消息发送者。
type FetchedSender struct {
	ID         string `json:"id"`
	OpenBotID  string `json:"open_bot_id"`
	Name       string `json:"name"`
	SenderType string `json:"sender_type"`
	TenantKey  string `json:"tenant_key,omitempty"`
}

// FetchedMessage 对应 `lark-cli im +messages-mget` / `+chat-messages-list` 返回的单条消息。
type FetchedMessage struct {
	MessageID       string           `json:"message_id"`
	MsgType         string           `json:"msg_type"`
	CreateTime      string           `json:"create_time"`
	Content         string           `json:"content"`
	Deleted         bool             `json:"deleted"`
	ReplyTo         string           `json:"reply_to,omitempty"`
	ParentID        string           `json:"parent_id,omitempty"`
	RootID          string           `json:"root_id,omitempty"`
	ThreadID        string           `json:"thread_id,omitempty"`
	MessagePosition json.Number      `json:"message_position,omitempty"`
	MessageAppLink  string           `json:"message_app_link,omitempty"`
	Mentions        []MessageMention `json:"mentions,omitempty"`
	Sender          FetchedSender    `json:"sender"`
	Resources       []struct {
		Key       string `json:"key"`
		Type      string `json:"type"`
		LocalPath string `json:"local_path"`
		Error     bool   `json:"error"`
	} `json:"resources"`
}

// MessagePosInt 解析飞书返回的消息位置序号，无效时返回 (0, false)。
func (m FetchedMessage) MessagePosInt() (int64, bool) {
	raw := strings.TrimSpace(m.MessagePosition.String())
	if raw == "" {
		return 0, false
	}
	var n int64
	if _, err := fmt.Sscanf(raw, "%d", &n); err != nil {
		return 0, false
	}
	return n, true
}

// UserClient 抽象以本机用户本人身份（--as user）访问飞书的能力，由 CLIClient 实现并支持单测注入。
type UserClient interface {
	ListUserChats(ctx context.Context, profile string) (ChatListResult, error)
	ListChatMessagesAsUser(ctx context.Context, profile, chatID string, start time.Time, pageLimit int) (msgs []FetchedMessage, hasMore bool, err error)
	ListRecentMessagesAsUser(ctx context.Context, profile, chatID string, limit int) ([]FetchedMessage, error)
	ListChatMembersAsUser(ctx context.Context, profile, chatID string) ([]ChatSender, error)
	GetMessageAsUser(ctx context.Context, profile, messageID, downloadDir string) (FetchedMessage, error)
	DownloadResourceAsUser(ctx context.Context, profile, messageID, fileKey, kind, outDir string) (string, error)
	ReplyTextAsUser(ctx context.Context, profile, messageID string, inThread bool, text string) (string, error)
	SendTextAsUser(ctx context.Context, profile, chatID, text string) (string, error)
	AddReactionAsUser(ctx context.Context, profile, messageID, emojiType string) error
}

type messageContextFetcher interface {
	GetMessage(ctx context.Context, profile, messageID, downloadDir string) (FetchedMessage, error)
	ListRecentMessages(ctx context.Context, profile, chatID string, limit int) ([]FetchedMessage, error)
}

// CardActionEvent 对应 `lark-cli event consume card.action.trigger --as bot` 的扁平输出。
type CardActionEvent struct {
	EventID     string `json:"event_id"`
	Timestamp   string `json:"timestamp"`
	OperatorID  string `json:"operator_id"`
	MessageID   string `json:"message_id"`
	ChatID      string `json:"chat_id"`
	Token       string `json:"token"`
	ActionTag   string `json:"action_tag"`
	ActionName  string `json:"action_name"`
	ActionValue string `json:"action_value"`
	FormValue   string `json:"form_value"`
	InputValue  string `json:"input_value"`
	Option      string `json:"option"`
}

// botReactionClient 抽象机器人身份给消息贴表情的可选能力（由 CLIClient 实现）。
type botReactionClient interface {
	AddReaction(ctx context.Context, profile, messageID, emojiType string) error
}

// botTextSender 抽象机器人身份直发纯文本消息的可选能力（引用回复失败时降级兜底）。
type botTextSender interface {
	SendText(ctx context.Context, profile, chatID, text string) (string, error)
}

// Client 抽象与本机 lark-cli 的交互，方便单测注入假实现。
type Client interface {
	Profiles(ctx context.Context) ([]ProfileInfo, error)
	OwnerOpenID(ctx context.Context, profile string) (string, error)
	Consume(ctx context.Context, profile, eventKey string, onReady func(), onLine func([]byte)) error
	SendCard(ctx context.Context, profile, chatID, cardJSON string) (string, error)
	ReplyCard(ctx context.Context, profile, messageID string, inThread bool, cardJSON string) (string, error)
	ReplyText(ctx context.Context, profile, messageID string, inThread bool, text string) (string, error)
	PatchCard(ctx context.Context, profile, cardMsgID, cardJSON string) error
	SendFile(ctx context.Context, profile, chatID, filePath string) error
	DownloadResource(ctx context.Context, profile, messageID, fileKey, kind, outDir string) (string, error)
}

// CLIClient 通过本机 `lark-cli` 执行长连接消费和消息/卡片接口。
type CLIClient struct {
	Bin string // 可选；为空时按 PATH 与常见安装目录查找 lark-cli
}

func (c *CLIClient) binary() (string, error) {
	if c.Bin != "" {
		return c.Bin, nil
	}
	if p, err := exec.LookPath("lark-cli"); err == nil {
		return p, nil
	}
	home, _ := os.UserHomeDir()
	candidates := []string{
		"/opt/homebrew/bin/lark-cli",
		"/usr/local/bin/lark-cli",
	}
	if home != "" {
		if matches, err := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "*", "bin", "lark-cli")); err == nil {
			for i := len(matches) - 1; i >= 0; i-- {
				candidates = append([]string{matches[i]}, candidates...)
			}
		}
		candidates = append(candidates, filepath.Join(home, ".local", "bin", "lark-cli"))
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", errors.New("lark-cli not found in PATH")
}

func cliEnv(bin string) []string {
	binDir := filepath.Dir(bin)
	extra := []string{binDir, "/opt/homebrew/bin", "/usr/local/bin"}
	base := os.Environ()
	out := make([]string, 0, len(base)+2)
	var curPath string
	for _, kv := range base {
		if strings.HasPrefix(kv, "PATH=") {
			curPath = strings.TrimPrefix(kv, "PATH=")
			continue
		}
		if strings.HasPrefix(kv, "LARK_CLI_NO_PROXY_WARN=") ||
			strings.HasPrefix(kv, "LARKSUITE_CLI_NO_UPDATE_NOTIFIER=") ||
			strings.HasPrefix(kv, "LARKSUITE_CLI_NO_SKILLS_NOTIFIER=") {
			continue
		}
		// lark-cli 在检测到 OpenClaw/Hermes 宿主变量时会拒绝写配置，按前缀统一剔除。
		if strings.HasPrefix(kv, "OPENCLAW_") || strings.HasPrefix(kv, "HERMES_") {
			continue
		}
		out = append(out, kv)
	}
	parts := make([]string, 0, len(extra)+1)
	seen := map[string]bool{}
	for _, p := range extra {
		if p != "" && p != "." && !seen[p] {
			seen[p] = true
			parts = append(parts, p)
		}
	}
	if curPath != "" {
		for _, p := range strings.Split(curPath, string(os.PathListSeparator)) {
			if p != "" && !seen[p] {
				seen[p] = true
				parts = append(parts, p)
			}
		}
	}
	out = append(out, "PATH="+strings.Join(parts, string(os.PathListSeparator)))
	out = append(out, "LARK_CLI_NO_PROXY_WARN=1")
	out = append(out, "LARKSUITE_CLI_NO_UPDATE_NOTIFIER=1")
	out = append(out, "LARKSUITE_CLI_NO_SKILLS_NOTIFIER=1")
	return out
}

type cliExecResult struct {
	stdout   []byte
	stderr   []byte
	exitCode int
	err      error
}

func (c *CLIClient) runDetailed(ctx context.Context, profile, dir string, stdin []byte, args ...string) cliExecResult {
	bin, err := c.binary()
	if err != nil {
		return cliExecResult{exitCode: -1, err: err}
	}
	full := make([]string, 0, len(args)+2)
	if profile != "" {
		full = append(full, "--profile", profile)
	}
	full = append(full, args...)
	cmd := exec.CommandContext(ctx, bin, full...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return cmd.Process.Kill()
	}
	cmd.WaitDelay = 500 * time.Millisecond
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = cliEnv(bin)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	exitCode := 0
	if err != nil {
		exitCode = -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exitCode = ee.ExitCode()
		}
	}
	return cliExecResult{
		stdout:   stdout.Bytes(),
		stderr:   stderr.Bytes(),
		exitCode: exitCode,
		err:      err,
	}
}

func (c *CLIClient) run(ctx context.Context, profile, dir string, stdin []byte, args ...string) ([]byte, error) {
	res := c.runDetailed(ctx, profile, dir, stdin, args...)
	if res.err != nil {
		msg := strings.TrimSpace(string(res.stderr))
		if msg == "" {
			msg = strings.TrimSpace(string(res.stdout))
		}
		if msg != "" {
			return res.stdout, fmt.Errorf("lark-cli %s: %s", strings.Join(args[:min(2, len(args))], " "), msg)
		}
		return res.stdout, res.err
	}
	return res.stdout, nil
}

func (c *CLIClient) Profiles(ctx context.Context) ([]ProfileInfo, error) {
	out, err := c.run(ctx, "", "", nil, "profile", "list")
	if err != nil {
		return nil, err
	}
	var list []ProfileInfo
	if err := json.Unmarshal(bytes.TrimSpace(out), &list); err != nil {
		return nil, fmt.Errorf("parse lark-cli profile list: %w", err)
	}
	return list, nil
}

func (c *CLIClient) OwnerOpenID(ctx context.Context, profile string) (string, error) {
	out, err := c.run(ctx, profile, "", nil, "auth", "status")
	if err != nil {
		return "", err
	}
	var st struct {
		Identities struct {
			User struct {
				OpenID string `json:"openId"`
			} `json:"user"`
		} `json:"identities"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &st); err != nil {
		return "", err
	}
	return strings.TrimSpace(st.Identities.User.OpenID), nil
}

func (c *CLIClient) BotIdentity(ctx context.Context, profile string) (BotIdentity, error) {
	var (
		wg              sync.WaitGroup
		botOpenID       string
		botAppName      string
		authAppID       string
		authOpenID      string
		authAppName     string
		botErr, authErr error
	)

	// 并发调用 /open-apis/bot/v3/info 与 auth status，避免两个命令串行挤占同一超时预算；
	// lark-cli auth status 的 identities.bot 仅返回就绪状态，不带 openId/appName。
	wg.Add(2)
	go func() {
		defer wg.Done()
		out, err := c.run(ctx, profile, "", nil, "api", "GET", "/open-apis/bot/v3/info", "--as", "bot")
		if err != nil {
			botErr = err
			return
		}
		botOpenID, botAppName, botErr = parseBotInfo(out)
	}()
	go func() {
		defer wg.Done()
		out, err := c.run(ctx, profile, "", nil, "auth", "status")
		if err != nil {
			authErr = err
			return
		}
		authAppID, authOpenID, authAppName, authErr = parseAuthStatusIdentity(out)
	}()
	wg.Wait()

	id := BotIdentity{
		BotOpenID:  firstNonEmpty(botOpenID, authOpenID),
		BotAppID:   authAppID,
		BotAppName: firstNonEmpty(botAppName, authAppName),
	}
	if id.BotOpenID == "" && id.BotAppID == "" && id.BotAppName == "" {
		if botErr != nil {
			return BotIdentity{}, botErr
		}
		if authErr != nil {
			return BotIdentity{}, authErr
		}
		return BotIdentity{}, errors.New("lark-cli returned empty bot identity")
	}
	if botErr != nil || authErr != nil {
		log.Printf("lark bot (%s): partial bot identity (botInfoErr=%v, authStatusErr=%v)", profile, botErr, authErr)
	}
	return id, nil
}

func parseBotInfo(raw []byte) (openID, appName string, err error) {
	var env struct {
		OK   *bool `json:"ok"`
		Data struct {
			OpenID  string `json:"open_id"`
			AppName string `json:"app_name"`
			Bot     struct {
				OpenID  string `json:"open_id"`
				AppName string `json:"app_name"`
			} `json:"bot"`
		} `json:"data"`
		Bot struct {
			OpenID  string `json:"open_id"`
			AppName string `json:"app_name"`
		} `json:"bot"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(raw), &env); err != nil {
		return "", "", err
	}
	if env.OK != nil && !*env.OK {
		return "", "", errors.New("bot info returned ok=false")
	}
	openID = firstNonEmpty(env.Data.OpenID, env.Data.Bot.OpenID, env.Bot.OpenID)
	appName = firstNonEmpty(env.Data.AppName, env.Data.Bot.AppName, env.Bot.AppName)
	if openID == "" && appName == "" {
		return "", "", errors.New("bot info missing open_id and app_name")
	}
	return openID, appName, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func parseAuthStatusIdentity(raw []byte) (appID, openID, appName string, err error) {
	var st struct {
		AppID      string `json:"appId"`
		Identities struct {
			Bot struct {
				OpenID  string `json:"openId"`
				AppName string `json:"appName"`
			} `json:"bot"`
		} `json:"identities"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(raw), &st); err != nil {
		return "", "", "", err
	}
	appID = strings.TrimSpace(st.AppID)
	openID = strings.TrimSpace(st.Identities.Bot.OpenID)
	appName = strings.TrimSpace(st.Identities.Bot.AppName)
	if appID == "" && openID == "" && appName == "" {
		return "", "", "", errors.New("auth status missing bot identity fields")
	}
	return appID, openID, appName, nil
}

// Consume 启动一个 `lark-cli --profile <p> event consume <eventKey> --as bot` 长连接子进程，
// 等待 stderr 出现 `[event] ready` 标记后逐行分发 stdout NDJSON；ctx 取消时关闭 stdin 优雅退出（不 kill -9）。
func (c *CLIClient) Consume(ctx context.Context, profile, eventKey string, onReady func(), onLine func([]byte)) error {
	bin, err := c.binary()
	if err != nil {
		return err
	}
	args := []string{}
	if profile != "" {
		args = append(args, "--profile", profile)
	}
	args = append(args, "event", "consume", eventKey, "--as", "bot")
	cmd := exec.Command(bin, args...)
	cmd.Env = cliEnv(bin)

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		stdinPipe.Close()
		return err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		stdinPipe.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		stdinPipe.Close()
		return err
	}

	// ctx 取消时优先关闭 stdin（lark-cli 的优雅退出契约），超时再发 SIGTERM
	stopDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = stdinPipe.Close()
			select {
			case <-stopDone:
			case <-time.After(3 * time.Second):
				if cmd.Process != nil {
					_ = cmd.Process.Signal(syscall.SIGTERM)
				}
			}
		case <-stopDone:
			_ = stdinPipe.Close()
		}
	}()

	var stderrMu sync.Mutex
	var stderrLines []string
	var stderrBytes int
	readyOnce := sync.Once{}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		rd := bufio.NewReaderSize(stderrPipe, 16*1024)
		for {
			line, eof := readCappedLine(rd, 16*1024)
			if line != "" {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(line, "[event] ready") {
					readyOnce.Do(func() {
						stderrMu.Lock()
						stderrLines = nil
						stderrBytes = 0
						stderrMu.Unlock()
						if onReady != nil {
							onReady()
						}
					})
				} else if line != "" && !strings.HasPrefix(line, "[event] ") {
					stderrMu.Lock()
					stderrLines = append(stderrLines, line)
					stderrBytes += len(line) + 1
					for len(stderrLines) > 200 || (stderrBytes > 64*1024 && len(stderrLines) > 1) {
						stderrBytes -= len(stderrLines[0]) + 1
						stderrLines = stderrLines[1:]
					}
					stderrMu.Unlock()
				}
			}
			if eof {
				return
			}
		}
	}()

	sc := bufio.NewScanner(stdoutPipe)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		raw := bytes.TrimSpace(sc.Bytes())
		if len(raw) == 0 {
			continue
		}
		cp := append([]byte(nil), raw...)
		if onLine != nil {
			onLine(cp)
		}
	}
	wg.Wait()
	waitErr := cmd.Wait()
	close(stopDone)
	if ctx.Err() != nil {
		return nil
	}
	stderrMu.Lock()
	msg := parseConsumeStderr(stderrLines)
	stderrMu.Unlock()
	if waitErr != nil {
		if msg != "" {
			return errors.New(msg)
		}
		return waitErr
	}
	if msg != "" {
		return errors.New(msg)
	}
	return io.EOF
}

// readCappedLine 读取一行文本，超长部分截断但持续排空至换行符，避免 stderr 超长行堵死子进程管道。
func readCappedLine(rd *bufio.Reader, maxBytes int) (string, bool) {
	var buf []byte
	for {
		frag, err := rd.ReadSlice('\n')
		if len(frag) > 0 && len(buf) < maxBytes {
			remain := maxBytes - len(buf)
			if len(frag) > remain {
				buf = append(buf, frag[:remain]...)
			} else {
				buf = append(buf, frag...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return string(buf), err != nil
	}
}

// parseConsumeStderr 从 lark-cli event consume 的 stderr 输出中提取错误原因，
// 兼容单行与多行缩进 JSON 错误信封；若无 JSON 信封则退回非告警文本行。
func parseConsumeStderr(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	var filtered []string
	for _, l := range lines {
		if strings.HasPrefix(l, "[lark-cli] [WARN]") || strings.HasPrefix(l, "[event] ") {
			continue
		}
		filtered = append(filtered, l)
	}
	if len(filtered) == 0 {
		return ""
	}
	joined := strings.Join(filtered, "\n")
	var lastJSONErr string
	for off := 0; off < len(joined); {
		idx := strings.IndexByte(joined[off:], '{')
		if idx < 0 {
			break
		}
		off += idx
		var env struct {
			OK    *bool `json:"ok"`
			Error struct {
				Message string `json:"message"`
				Hint    string `json:"hint"`
			} `json:"error"`
		}
		dec := json.NewDecoder(strings.NewReader(joined[off:]))
		if err := dec.Decode(&env); err == nil {
			if env.OK != nil && !*env.OK && strings.TrimSpace(env.Error.Message) != "" {
				msg := strings.TrimSpace(env.Error.Message)
				if hint := strings.TrimSpace(env.Error.Hint); hint != "" {
					msg += " (" + hint + ")"
				}
				lastJSONErr = msg
			}
			consumed := int(dec.InputOffset())
			if consumed <= 0 {
				off++
			} else {
				off += consumed
			}
			continue
		}
		off++
	}
	if lastJSONErr != "" {
		return lastJSONErr
	}
	msg := strings.Join(filtered, "; ")
	if len(msg) > 300 {
		msg = truncateUTF8(msg, 300) + "..."
	}
	return msg
}

func parseLarkMessageID(out []byte) (string, error) {
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			MessageID string `json:"message_id"`
		} `json:"data"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &env); err != nil {
		return "", fmt.Errorf("parse lark message response: %w", err)
	}
	if !env.OK {
		if env.Error.Message != "" {
			return "", errors.New(env.Error.Message)
		}
		return "", errors.New("lark message API returned ok=false")
	}
	return env.Data.MessageID, nil
}

func (c *CLIClient) SendCard(ctx context.Context, profile, chatID, cardJSON string) (string, error) {
	out, err := c.run(ctx, profile, "", []byte(cardJSON),
		"im", "+messages-send", "--as", "bot", "--chat-id", chatID, "--msg-type", "interactive", "--content", "-")
	if err != nil {
		return "", err
	}
	return parseLarkMessageID(out)
}

// SendCardToUser 以机器人身份向指定 open_id（主人 1:1 单聊）发送交互卡片，供 Bot 详情页验收卡片回调闭环。
func (c *CLIClient) SendCardToUser(ctx context.Context, profile, userOpenID, cardJSON string) (string, error) {
	out, err := c.run(ctx, profile, "", []byte(cardJSON),
		"im", "+messages-send", "--as", "bot", "--user-id", strings.TrimSpace(userOpenID), "--msg-type", "interactive", "--content", "-")
	if err != nil {
		return "", err
	}
	return parseLarkMessageID(out)
}

func (c *CLIClient) ReplyCard(ctx context.Context, profile, messageID string, inThread bool, cardJSON string) (string, error) {
	args := []string{"im", "+messages-reply", "--as", "bot", "--message-id", messageID, "--msg-type", "interactive", "--content", "-"}
	if inThread {
		args = append(args, "--reply-in-thread")
	}
	out, err := c.run(ctx, profile, "", []byte(cardJSON), args...)
	if err != nil {
		return "", err
	}
	return parseLarkMessageID(out)
}

// ReplyText 以机器人身份引用回复纯文本消息；使用 --msg-type text --content JSON 避免首字符 @ 被 lark-cli 误判为文件。
func (c *CLIClient) ReplyText(ctx context.Context, profile, messageID string, inThread bool, text string) (string, error) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return "", errors.New("message ID is required")
	}
	if strings.TrimSpace(text) == "" {
		return "", errors.New("reply text is required")
	}
	payload, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return "", err
	}
	args := []string{
		"im", "+messages-reply", "--as", "bot",
		"--message-id", messageID,
		"--msg-type", "text", "--content", "-",
		"--format", "json",
	}
	if inThread {
		args = append(args, "--reply-in-thread")
	}
	out, err := c.run(ctx, profile, "", payload, args...)
	if err != nil {
		return "", err
	}
	return parseLarkMessageID(out)
}

// SendText 以机器人身份向指定会话发送纯文本消息，供引用回复失败时兜底直发。
func (c *CLIClient) SendText(ctx context.Context, profile, chatID, text string) (string, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return "", errors.New("chat ID is required")
	}
	if strings.TrimSpace(text) == "" {
		return "", errors.New("message text is required")
	}
	payload, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return "", err
	}
	out, err := c.run(ctx, profile, "", payload,
		"im", "+messages-send", "--as", "bot",
		"--chat-id", chatID,
		"--msg-type", "text", "--content", "-",
		"--format", "json")
	if err != nil {
		return "", err
	}
	return parseLarkMessageID(out)
}

// AddReaction 以机器人身份给指定消息贴表情（如 Typing），失败时返回错误供网关降级发进度卡。
func (c *CLIClient) AddReaction(ctx context.Context, profile, messageID, emojiType string) error {
	messageID = strings.TrimSpace(messageID)
	emojiType = strings.TrimSpace(emojiType)
	if messageID == "" || emojiType == "" {
		return errors.New("message ID and emoji type are required")
	}
	paramsJSON, err := json.Marshal(map[string]string{"message_id": messageID})
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{
		"reaction_type": map[string]string{"emoji_type": emojiType},
	})
	if err != nil {
		return err
	}
	out, err := c.run(ctx, profile, "", body,
		"im", "reactions", "create", "--as", "bot",
		"--params", string(paramsJSON),
		"--data", "-", "--format", "json")
	if err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) == 0 {
		return nil
	}
	var env struct {
		OK    *bool `json:"ok"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return fmt.Errorf("parse lark reaction response: %w", err)
	}
	if env.OK != nil && !*env.OK {
		if msg := strings.TrimSpace(env.Error.Message); msg != "" {
			return errors.New(msg)
		}
		return errors.New("lark reaction API returned ok=false")
	}
	return nil
}

func (c *CLIClient) PatchCard(ctx context.Context, profile, cardMsgID, cardJSON string) error {
	body, err := json.Marshal(map[string]string{"content": cardJSON})
	if err != nil {
		return err
	}
	out, err := c.run(ctx, profile, "", body,
		"im", "messages", "patch", "--as", "bot", "--message-id", cardMsgID, "--data", "-")
	if err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) == 0 {
		return nil
	}
	var env struct {
		OK    *bool `json:"ok"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return fmt.Errorf("parse lark patch card response: %w", err)
	}
	if env.OK != nil && !*env.OK {
		if msg := strings.TrimSpace(env.Error.Message); msg != "" {
			return errors.New(msg)
		}
		return errors.New("lark patch card API returned ok=false")
	}
	return nil
}

func (c *CLIClient) SendFile(ctx context.Context, profile, chatID, filePath string) error {
	dir := filepath.Dir(filePath)
	base := filepath.Base(filePath)
	_, err := c.run(ctx, profile, dir, nil,
		"im", "+messages-send", "--as", "bot", "--chat-id", chatID, "--file", base)
	return err
}

func (c *CLIClient) DownloadResource(ctx context.Context, profile, messageID, fileKey, kind, outDir string) (string, error) {
	if kind != "image" {
		kind = "file"
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return "", err
	}
	name := filepath.Base(fileKey)
	if name == "" || name == "." || name == "/" {
		name = "resource"
	}
	out, err := c.run(ctx, profile, outDir, nil,
		"im", "+messages-resources-download", "--as", "bot",
		"--message-id", messageID, "--file-key", fileKey, "--type", kind, "--output", name)
	if err != nil {
		return "", err
	}
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Path string `json:"path"`
			File string `json:"file"`
		} `json:"data"`
	}
	if json.Unmarshal(bytes.TrimSpace(out), &env) == nil && env.OK {
		if p := env.Data.Path; p != "" {
			if filepath.IsAbs(p) {
				return p, nil
			}
			return filepath.Join(outDir, p), nil
		}
		if p := env.Data.File; p != "" {
			if filepath.IsAbs(p) {
				return p, nil
			}
			return filepath.Join(outDir, p), nil
		}
	}
	// lark-cli 可能按 Content-Type 补了后缀，扫描目录找匹配文件
	matches, _ := filepath.Glob(filepath.Join(outDir, name+"*"))
	if len(matches) > 0 {
		return matches[0], nil
	}
	return filepath.Join(outDir, name), nil
}

func (c *CLIClient) GetMessage(ctx context.Context, profile, messageID, downloadDir string) (FetchedMessage, error) {
	if messageID == "" {
		return FetchedMessage{}, errors.New("message ID is required")
	}
	args := []string{"im", "+messages-mget", "--as", "bot", "--message-ids", messageID, "--no-reactions", "--format", "json"}
	if downloadDir != "" {
		if err := os.MkdirAll(downloadDir, 0o700); err != nil {
			return FetchedMessage{}, err
		}
		args = append(args, "--download-resources")
	}
	out, err := c.run(ctx, profile, downloadDir, nil, args...)
	if err != nil {
		return FetchedMessage{}, err
	}
	msgs, err := parseFetchedMessages(out)
	if err != nil {
		return FetchedMessage{}, err
	}
	if len(msgs) == 0 {
		return FetchedMessage{}, errors.New("message not found")
	}
	msg := msgs[0]
	if downloadDir != "" {
		for i := range msg.Resources {
			if p := strings.TrimSpace(msg.Resources[i].LocalPath); p != "" && !filepath.IsAbs(p) {
				msg.Resources[i].LocalPath = filepath.Join(downloadDir, p)
			}
		}
	}
	return msg, nil
}

func (c *CLIClient) ListRecentMessages(ctx context.Context, profile, chatID string, limit int) ([]FetchedMessage, error) {
	if chatID == "" || limit <= 0 {
		return nil, nil
	}
	if limit > 50 {
		limit = 50
	}
	out, err := c.run(ctx, profile, "", nil,
		"im", "+chat-messages-list", "--as", "bot",
		"--chat-id", chatID, "--order", "desc",
		"--page-size", fmt.Sprintf("%d", limit),
		"--no-reactions", "--format", "json")
	if err != nil {
		return nil, err
	}
	return parseFetchedMessages(out)
}

func (c *CLIClient) ListRecentThreadMessages(ctx context.Context, profile, threadID string, limit int) ([]FetchedMessage, error) {
	if threadID == "" || limit <= 0 {
		return nil, nil
	}
	if limit > 50 {
		limit = 50
	}
	out, err := c.run(ctx, profile, "", nil,
		"im", "+threads-messages-list", "--as", "bot",
		"--thread", threadID, "--order", "desc",
		"--page-size", fmt.Sprintf("%d", limit),
		"--no-reactions", "--format", "json")
	if err != nil {
		return nil, err
	}
	return parseFetchedMessages(out)
}

func parseFetchedMessages(out []byte) ([]FetchedMessage, error) {
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Messages []FetchedMessage `json:"messages"`
		} `json:"data"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &env); err != nil {
		return nil, fmt.Errorf("parse lark messages response: %w", err)
	}
	if !env.OK {
		if env.Error.Message != "" {
			return nil, errors.New(env.Error.Message)
		}
		return nil, errors.New("lark messages API returned ok=false")
	}
	return env.Data.Messages, nil
}

// ListBotChats 拉取该机器人 profile 真实已加入的飞书群列表（按活跃时间倒序，最多自动翻 5 页共 500 个群）。
func (c *CLIClient) ListBotChats(ctx context.Context, profile string) (ChatListResult, error) {
	out, err := c.run(ctx, profile, "", nil,
		"im", "+chat-list", "--as", "bot",
		"--page-all", "--page-size", "100", "--page-limit", "5", "--page-delay", "0",
		"--sort", "active_time", "--format", "json")
	if err != nil {
		return ChatListResult{}, err
	}
	return parseBotChats(out)
}

func parseBotChats(out []byte) (ChatListResult, error) {
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Chats []struct {
				ChatID        string `json:"chat_id"`
				Name          string `json:"name"`
				Description   string `json:"description"`
				ChatMode      string `json:"chat_mode"`
				ChatStatus    string `json:"chat_status"`
				External      bool   `json:"external"`
				P2PTargetType string `json:"p2p_target_type"`
				P2PTargetID   string `json:"p2p_target_id"`
			} `json:"chats"`
			HasMore bool `json:"has_more"`
		} `json:"data"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &env); err != nil {
		return ChatListResult{}, fmt.Errorf("parse lark chats response: %w", err)
	}
	if !env.OK {
		if env.Error.Message != "" {
			return ChatListResult{}, errors.New(env.Error.Message)
		}
		return ChatListResult{}, errors.New("lark chats API returned ok=false")
	}
	chats := make([]ChatInfo, 0, len(env.Data.Chats))
	seen := map[string]bool{}
	for _, c := range env.Data.Chats {
		id := strings.TrimSpace(c.ChatID)
		if id == "" || seen[id] {
			continue
		}
		if st := strings.ToLower(strings.TrimSpace(c.ChatStatus)); st != "" && st != "normal" {
			continue
		}
		chatType := "group"
		peerID := ""
		if strings.EqualFold(strings.TrimSpace(c.ChatMode), "p2p") {
			// 个人分身私聊仅面向同租户真人同事，自动跳过机器人/系统通知及跨租户外部联系人单聊。
			if c.External {
				continue
			}
			if pt := strings.ToLower(strings.TrimSpace(c.P2PTargetType)); pt != "" && pt != "user" {
				continue
			}
			chatType = "p2p"
			peerID = strings.TrimSpace(c.P2PTargetID)
		}
		seen[id] = true
		name := strings.TrimSpace(c.Name)
		if name == "" {
			name = id
		}
		chats = append(chats, ChatInfo{
			ChatID:      id,
			ChatType:    chatType,
			PeerID:      peerID,
			Name:        name,
			Description: strings.TrimSpace(c.Description),
		})
	}
	return ChatListResult{Chats: chats, HasMore: env.Data.HasMore}, nil
}

// ListChatMembers 拉取指定飞书群的全部成员与机器人（自动翻页，最多 5 页）。
func (c *CLIClient) ListChatMembers(ctx context.Context, profile, chatID string) ([]ChatSender, error) {
	if strings.TrimSpace(chatID) == "" {
		return nil, nil
	}
	out, err := c.run(ctx, profile, "", nil,
		"im", "+chat-members-list", "--as", "bot",
		"--chat-id", strings.TrimSpace(chatID),
		"--page-all", "--page-limit", "5", "--page-delay", "0",
		"--format", "json")
	if err != nil {
		return nil, err
	}
	return parseChatMembers(out)
}

func parseChatMembers(out []byte) ([]ChatSender, error) {
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Bots []struct {
				AppID    string `json:"app_id"`
				MemberID string `json:"member_id"`
				Name     string `json:"name"`
			} `json:"bots"`
			Users []struct {
				MemberID string `json:"member_id"`
				Name     string `json:"name"`
			} `json:"users"`
		} `json:"data"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &env); err != nil {
		return nil, fmt.Errorf("parse lark chat members response: %w", err)
	}
	if !env.OK {
		if env.Error.Message != "" {
			return nil, errors.New(env.Error.Message)
		}
		return nil, errors.New("lark chat members API returned ok=false")
	}
	outList := make([]ChatSender, 0, len(env.Data.Bots)+len(env.Data.Users))
	seen := map[string]bool{}
	for _, b := range env.Data.Bots {
		appID := strings.TrimSpace(b.AppID)
		memberID := strings.TrimSpace(b.MemberID)
		id := appID
		alt := memberID
		if id == "" {
			id = memberID
			alt = ""
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		name := strings.TrimSpace(b.Name)
		if name == "" {
			name = id
		}
		outList = append(outList, ChatSender{
			ID:         id,
			AltID:      alt,
			Name:       name,
			SenderType: "app",
		})
	}
	for _, u := range env.Data.Users {
		id := strings.TrimSpace(u.MemberID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		name := strings.TrimSpace(u.Name)
		if name == "" {
			name = id
		}
		outList = append(outList, ChatSender{
			ID:         id,
			Name:       name,
			SenderType: "user",
		})
	}
	return outList, nil
}

// ListUserChats 拉取本机登录用户（--as user）已加入的飞书群与真人同事私聊列表。
func (c *CLIClient) ListUserChats(ctx context.Context, profile string) (ChatListResult, error) {
	out, err := c.run(ctx, profile, "", nil,
		"im", "+chat-list", "--as", "user",
		"--types", "p2p,group",
		"--page-all", "--page-size", "100", "--page-limit", "5", "--page-delay", "0",
		"--sort", "active_time", "--format", "json")
	if err != nil {
		return ChatListResult{}, err
	}
	return parseBotChats(out)
}

// ListChatMessagesAsUser 按降序拉取最新群消息页（最多 pageLimit 页，每页 50 条），
// 供个人飞书分身稳态轮询一直追到最新消息并按 cursor 截断，避免高频群卡在旧时间窗口前段。
func (c *CLIClient) ListChatMessagesAsUser(ctx context.Context, profile, chatID string, start time.Time, pageLimit int) ([]FetchedMessage, bool, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return nil, false, errors.New("chat ID is required")
	}
	if pageLimit <= 0 {
		pageLimit = 5
	}
	args := []string{
		"im", "+chat-messages-list", "--as", "user",
		"--chat-id", chatID,
		"--order", "desc",
		"--page-size", "50",
		"--page-all", "--page-limit", fmt.Sprintf("%d", pageLimit), "--page-delay", "0",
		"--no-reactions", "--format", "json",
	}
	if !start.IsZero() {
		args = append(args, "--start", start.UTC().Format(time.RFC3339))
	}
	out, err := c.run(ctx, profile, "", nil, args...)
	if err != nil {
		return nil, false, err
	}
	return parseFetchedMessagesPage(out)
}

// GetMessageAsUser 以本人身份拉取单条消息及其附件（供无机器人的个人分身群读取被引用父消息）。
func (c *CLIClient) GetMessageAsUser(ctx context.Context, profile, messageID, downloadDir string) (FetchedMessage, error) {
	if messageID == "" {
		return FetchedMessage{}, errors.New("message ID is required")
	}
	args := []string{"im", "+messages-mget", "--as", "user", "--message-ids", messageID, "--no-reactions", "--format", "json"}
	if downloadDir != "" {
		if err := os.MkdirAll(downloadDir, 0o700); err != nil {
			return FetchedMessage{}, err
		}
		args = append(args, "--download-resources")
	}
	out, err := c.run(ctx, profile, downloadDir, nil, args...)
	if err != nil {
		return FetchedMessage{}, err
	}
	msgs, err := parseFetchedMessages(out)
	if err != nil {
		return FetchedMessage{}, err
	}
	if len(msgs) == 0 {
		return FetchedMessage{}, errors.New("message not found")
	}
	msg := msgs[0]
	if downloadDir != "" {
		for i := range msg.Resources {
			if p := strings.TrimSpace(msg.Resources[i].LocalPath); p != "" && !filepath.IsAbs(p) {
				msg.Resources[i].LocalPath = filepath.Join(downloadDir, p)
			}
		}
	}
	return msg, nil
}

// DownloadResourceAsUser 以本人身份下载消息中的图片或文件附件。
func (c *CLIClient) DownloadResourceAsUser(ctx context.Context, profile, messageID, fileKey, kind, outDir string) (string, error) {
	if kind != "image" {
		kind = "file"
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return "", err
	}
	name := filepath.Base(fileKey)
	if name == "" || name == "." || name == "/" {
		name = "resource"
	}
	out, err := c.run(ctx, profile, outDir, nil,
		"im", "+messages-resources-download", "--as", "user",
		"--message-id", messageID, "--file-key", fileKey, "--type", kind, "--output", name)
	if err != nil {
		return "", err
	}
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Path string `json:"path"`
			File string `json:"file"`
		} `json:"data"`
	}
	if json.Unmarshal(bytes.TrimSpace(out), &env) == nil && env.OK {
		if p := env.Data.Path; p != "" {
			if filepath.IsAbs(p) {
				return p, nil
			}
			return filepath.Join(outDir, p), nil
		}
		if p := env.Data.File; p != "" {
			if filepath.IsAbs(p) {
				return p, nil
			}
			return filepath.Join(outDir, p), nil
		}
	}
	matches, _ := filepath.Glob(filepath.Join(outDir, name+"*"))
	if len(matches) > 0 {
		return matches[0], nil
	}
	return filepath.Join(outDir, name), nil
}

// ListRecentMessagesAsUser 拉取用户可见群的最近 N 条消息（倒序，用于初始化游标与上下文补齐）。
func (c *CLIClient) ListRecentMessagesAsUser(ctx context.Context, profile, chatID string, limit int) ([]FetchedMessage, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" || limit <= 0 {
		return nil, nil
	}
	if limit > 50 {
		limit = 50
	}
	out, err := c.run(ctx, profile, "", nil,
		"im", "+chat-messages-list", "--as", "user",
		"--chat-id", chatID, "--order", "desc",
		"--page-size", fmt.Sprintf("%d", limit),
		"--no-reactions", "--format", "json")
	if err != nil {
		return nil, err
	}
	return parseFetchedMessages(out)
}

// ListChatMembersAsUser 以本人身份拉取群成员，供白名单与 @mention 名字解析。
func (c *CLIClient) ListChatMembersAsUser(ctx context.Context, profile, chatID string) ([]ChatSender, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return nil, nil
	}
	out, err := c.run(ctx, profile, "", nil,
		"im", "+chat-members-list", "--as", "user",
		"--chat-id", chatID,
		"--page-all", "--page-limit", "5", "--page-delay", "0",
		"--format", "json")
	if err != nil {
		return nil, err
	}
	return parseChatMembers(out)
}

// ReplyTextAsUser 以本人身份回复纯文本消息；使用 --msg-type text --content JSON 避免首字符 @ 被 lark-cli 误判为文件。
func (c *CLIClient) ReplyTextAsUser(ctx context.Context, profile, messageID string, inThread bool, text string) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", errors.New("reply text is required")
	}
	payload, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return "", err
	}
	args := []string{
		"im", "+messages-reply", "--as", "user",
		"--message-id", strings.TrimSpace(messageID),
		"--msg-type", "text", "--content", "-",
		"--format", "json",
	}
	if inThread {
		args = append(args, "--reply-in-thread")
	}
	out, err := c.run(ctx, profile, "", payload, args...)
	if err != nil {
		return "", err
	}
	return parseLarkMessageID(out)
}

// SendTextAsUser 以本人身份向指定群发送纯文本消息。
func (c *CLIClient) SendTextAsUser(ctx context.Context, profile, chatID, text string) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", errors.New("message text is required")
	}
	payload, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return "", err
	}
	out, err := c.run(ctx, profile, "", payload,
		"im", "+messages-send", "--as", "user",
		"--chat-id", strings.TrimSpace(chatID),
		"--msg-type", "text", "--content", "-",
		"--format", "json")
	if err != nil {
		return "", err
	}
	return parseLarkMessageID(out)
}

// AddReactionAsUser 以本人身份给指定消息贴表情（如 Typing），失败不阻塞主流程。
func (c *CLIClient) AddReactionAsUser(ctx context.Context, profile, messageID, emojiType string) error {
	messageID = strings.TrimSpace(messageID)
	emojiType = strings.TrimSpace(emojiType)
	if messageID == "" || emojiType == "" {
		return nil
	}
	paramsJSON, err := json.Marshal(map[string]string{"message_id": messageID})
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{
		"reaction_type": map[string]string{"emoji_type": emojiType},
	})
	if err != nil {
		return err
	}
	_, err = c.run(ctx, profile, "", body,
		"im", "reactions", "create", "--as", "user",
		"--params", string(paramsJSON),
		"--data", "-", "--format", "json")
	return err
}

func parseFetchedMessagesPage(out []byte) ([]FetchedMessage, bool, error) {
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Messages []FetchedMessage `json:"messages"`
			HasMore  bool             `json:"has_more"`
		} `json:"data"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &env); err != nil {
		return nil, false, fmt.Errorf("parse lark messages response: %w", err)
	}
	if !env.OK {
		if env.Error.Message != "" {
			return nil, false, errors.New(env.Error.Message)
		}
		return nil, false, errors.New("lark messages API returned ok=false")
	}
	return env.Data.Messages, env.Data.HasMore, nil
}
