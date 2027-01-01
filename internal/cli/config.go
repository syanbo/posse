package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"posse/internal/agent"
	"posse/internal/daemon"
	"posse/internal/rpc"
)

type configEntry struct {
	Key     string `json:"key"`
	Scope   string `json:"scope"`
	Value   any    `json:"value"`
	Default any    `json:"default"`
	Summary string `json:"summary"`
}

type configKeySpec struct {
	key     string
	scope   string // "agent" | "ui"
	summary string
}

var configKeySpecs = []configKeySpec{
	// agent 层（$POSSE_HOME/agents.json，写操作经 daemon config.set 受托管终端拦截保护）
	{"permissions", "agent", "Global agent permission mode (ask | skip)"},
	{"agents.disabled", "agent", "Disabled agents (comma-separated, e.g. grok,opencode)"},
	{"agents.order", "agent", "Agent priority order (comma-separated)"},
	{"restore-all", "agent", "Restore all terminals on daemon startup (true | false)"},
	{"history-recall", "agent", "Allow personal terminals to recall past sessions (true | false)"},
	{"inline-images", "agent", "Enable Kitty inline terminal images (true | false)"},
	{"chat-dir", "agent", "Default directory for draft sessions (absolute path or default)"},
	{"worktree-dir", "agent", "Root directory for managed git worktrees (absolute path or default)"},
	{"worker-idle-minutes", "agent", "Discussion idle worker reclaim threshold in minutes (0 disables)"},
	// ui 层（$POSSE_HOME/ui.json，修改后热同步至运行中的桌面窗口）
	{"default-session-view", "ui", "Default view for Agent sessions (terminal | chat)"},
	{"close-confirm", "ui", "Confirm before closing running sessions or terminals (true | false)"},
	{"notify", "ui", "Enable desktop system notifications (true | false)"},
	{"badge", "ui", "Show pending count badge on Dock icon (true | false)"},
	{"auto-save", "ui", "Auto-save modified editor files (true | false)"},
	{"auto-save-blur", "ui", "Auto-save when editor loses focus (true | false)"},
	{"auto-save-idle", "ui", "Auto-save after editing stops (true | false)"},
	{"auto-save-idle-sec", "ui", "Auto-save idle delay in seconds (1 | 3 | 5 | 15)"},
	{"copy-on-select", "ui", "Copy terminal selection automatically on mouse up (true | false)"},
	{"link-click-opens", "ui", "Open terminal links on single click instead of Cmd+click (true | false)"},
	{"link-swap-system", "ui", "Swap in-app vs system browser opening for terminal links (true | false)"},
	{"project-meta", "ui", "Show branch and path metadata on sidebar projects (true | false)"},
	{"workspace-meta", "ui", "Show branch metadata on sidebar workspaces (true | false)"},
	{"files-panel-shared", "ui", "Share right files panel open state across all projects (true | false)"},
	{"git-in-tab-bar", "ui", "Show branch and Git log controls in tab bar instead of status bar (true | false)"},
	{"double-shift", "ui", "Open Search Everywhere on double Shift (true | false)"},
}

var validAutoSaveIdleSecs = []int{1, 3, 5, 15}

func findConfigSpec(key string) (configKeySpec, bool) {
	k := strings.ToLower(strings.TrimSpace(key))
	for _, sp := range configKeySpecs {
		if sp.key == k {
			return sp, true
		}
	}
	return configKeySpec{}, false
}

func knownConfigKeys() string {
	keys := make([]string, len(configKeySpecs))
	for i, sp := range configKeySpecs {
		keys[i] = sp.key
	}
	return strings.Join(keys, ", ")
}

func (e *env) notifyAppConfigReload() bool {
	sock := rpc.AppCtlSocket(e.home)
	if _, err := os.Stat(sock); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return rpc.Call(ctx, sock, "config.reload", nil, nil) == nil
}

func rawBool(m map[string]any, key string) bool {
	b, _ := m[key].(bool)
	return b
}

func rawString(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func rawInt(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

func setOrDeleteUI(m map[string]any, key string, val any, isDefault bool) {
	if isDefault {
		delete(m, key)
		return
	}
	m[key] = val
}

func readConfigEntries(home string) ([]configEntry, error) {
	uiRaw, err := readUIStateRaw(home)
	if err != nil {
		return nil, err
	}
	disabled := agent.Disabled(home)
	if disabled == nil {
		disabled = []string{}
	}
	order := agent.Order(home)
	if len(order) == 0 {
		order = slices.Clone(agent.Known)
	}
	defaultView := strings.TrimSpace(rawString(uiRaw, "defaultSessionView"))
	if defaultView != "chat" {
		defaultView = "terminal"
	}
	idleSec := rawInt(uiRaw, "autoSaveIdleSec")
	if !slices.Contains(validAutoSaveIdleSecs, idleSec) {
		idleSec = 3
	}

	valByKey := map[string][2]any{
		"permissions":          {agent.PermissionMode(home), agent.PermissionSkip},
		"agents.disabled":      {disabled, []string{}},
		"agents.order":         {order, slices.Clone(agent.Known)},
		"restore-all":          {agent.RestoreAll(home), false},
		"history-recall":       {agent.HistoryRecall(home), false},
		"inline-images":        {agent.InlineImages(home), true},
		"chat-dir":             {agent.ChatDir(home), agent.DefaultChatDir()},
		"worktree-dir":         {agent.WorktreeDir(home), agent.DefaultWorktreeDir(home)},
		"worker-idle-minutes":  {agent.WorkerIdleMinutes(home), int(agent.DefaultWorkerIdleTTL / time.Minute)},
		"default-session-view": {defaultView, "terminal"},
		"close-confirm":        {!rawBool(uiRaw, "closeNoConfirm"), true},
		"notify":               {!rawBool(uiRaw, "notifyOff"), true},
		"badge":                {!rawBool(uiRaw, "badgeOff"), true},
		"auto-save":            {rawBool(uiRaw, "autoSave"), false},
		"auto-save-blur":       {!rawBool(uiRaw, "autoSaveBlurOff"), true},
		"auto-save-idle":       {!rawBool(uiRaw, "autoSaveIdleOff"), true},
		"auto-save-idle-sec":   {idleSec, 3},
		"copy-on-select":       {rawBool(uiRaw, "termCopyOnSelect"), false},
		"link-click-opens":     {rawBool(uiRaw, "linkClickOpens"), false},
		"link-swap-system":     {rawBool(uiRaw, "linkSwapSystem"), false},
		"project-meta":         {!rawBool(uiRaw, "projectMetaHidden"), true},
		"workspace-meta":       {!rawBool(uiRaw, "workspaceMetaHidden"), true},
		"files-panel-shared":   {rawBool(uiRaw, "filesPanelShared"), false},
		"git-in-tab-bar":       {rawBool(uiRaw, "gitInTabBar"), false},
		"double-shift":         {rawBool(uiRaw, "doubleShift"), false},
	}
	entries := make([]configEntry, 0, len(configKeySpecs))
	for _, sp := range configKeySpecs {
		pair := valByKey[sp.key]
		entries = append(entries, configEntry{
			Key:     sp.key,
			Scope:   sp.scope,
			Value:   pair[0],
			Default: pair[1],
			Summary: sp.summary,
		})
	}
	return entries, nil
}

func formatConfigValue(v any) string {
	switch x := v.(type) {
	case []string:
		if len(x) == 0 {
			return "-"
		}
		return strings.Join(x, ",")
	default:
		return fmt.Sprint(x)
	}
}

func cmdConfigList(e *env, args []string) error {
	fs := flag.NewFlagSet("config list", flag.ContinueOnError)
	scope := fs.String("scope", "all", "filter by scope: all, agent, or ui")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse config list [--scope all|agent|ui]")
	}
	sc := strings.ToLower(strings.TrimSpace(*scope))
	if sc != "all" && sc != "agent" && sc != "ui" {
		return fmt.Errorf("--scope must be all, agent, or ui")
	}
	entries, err := readConfigEntries(e.home)
	if err != nil {
		return err
	}
	filtered := make([]configEntry, 0, len(entries))
	for _, item := range entries {
		if sc == "all" || item.Scope == sc {
			filtered = append(filtered, item)
		}
	}
	return e.emit(map[string]any{"items": filtered}, func() {
		tw := e.table()
		fmt.Fprintln(tw, "KEY\tSCOPE\tVALUE\tDEFAULT")
		for _, item := range filtered {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", item.Key, item.Scope, formatConfigValue(item.Value), formatConfigValue(item.Default))
		}
		_ = tw.Flush()
	})
}

func cmdConfigGet(e *env, args []string) error {
	fs := flag.NewFlagSet("config get", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "config get"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse config get <key>")
	}
	sp, ok := findConfigSpec(pos[0])
	if !ok {
		return fmt.Errorf("unknown config key %q (valid: %s)", pos[0], knownConfigKeys())
	}
	entries, err := readConfigEntries(e.home)
	if err != nil {
		return err
	}
	for _, item := range entries {
		if item.Key == sp.key {
			return e.emit(item, func() {
				fmt.Fprintln(e.out, formatConfigValue(item.Value))
			})
		}
	}
	return fmt.Errorf("config key %q not found", sp.key)
}

func cmdConfigSet(e *env, args []string) error {
	fs := flag.NewFlagSet("config set", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "config set"); err != nil {
		return err
	}
	if len(pos) > 2 {
		return fmt.Errorf("usage: posse config set <key> <value>")
	}
	return applyConfigChange(e, pos[0], pos[1], false)
}

func cmdConfigReset(e *env, args []string) error {
	fs := flag.NewFlagSet("config reset", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "config reset"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse config reset <key>")
	}
	return applyConfigChange(e, pos[0], "", true)
}

func parseConfigBool(key, raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "on", "1", "yes":
		return true, nil
	case "false", "off", "0", "no":
		return false, nil
	default:
		return false, fmt.Errorf("config %q expects true or false (got %q)", key, raw)
	}
}

func applyConfigChange(e *env, rawKey, rawVal string, reset bool) error {
	sp, ok := findConfigSpec(rawKey)
	if !ok {
		return fmt.Errorf("unknown config key %q (valid: %s)", rawKey, knownConfigKeys())
	}

	if sp.scope == "agent" {
		params := map[string]any{
			"key":    sp.key,
			"reset":  reset,
			"caller": caller(),
		}
		if !reset {
			val, err := parseAgentConfigCLIValue(sp.key, rawVal)
			if err != nil {
				return err
			}
			params["value"] = val
		}
		var state daemon.AgentConfigState
		if err := e.call("config.set", params, &state); err != nil {
			return err
		}
		// inline-images 同时持久化在 agents.json 和 ui.json，与桌面端 setInlineImages 保持一致。
		if sp.key == "inline-images" {
			if raw, rerr := readUIStateRaw(e.home); rerr == nil {
				setOrDeleteUI(raw, "termInlineImagesOff", !state.InlineImages, state.InlineImages)
				_ = writeUIStateRaw(e.home, raw)
			}
		}
	} else {
		raw, err := readUIStateRaw(e.home)
		if err != nil {
			return err
		}
		if err := applyUIConfigKey(raw, sp.key, rawVal, reset); err != nil {
			return err
		}
		if err := writeUIStateRaw(e.home, raw); err != nil {
			return err
		}
	}

	reloaded := e.notifyAppConfigReload()
	entries, err := readConfigEntries(e.home)
	if err != nil {
		return err
	}
	var updated configEntry
	for _, item := range entries {
		if item.Key == sp.key {
			updated = item
			break
		}
	}
	return e.emit(map[string]any{
		"item":        updated,
		"appReloaded": reloaded,
	}, func() {
		fmt.Fprintf(e.out, "%s = %s\n", updated.Key, formatConfigValue(updated.Value))
	})
}

func parseAgentConfigCLIValue(key, raw string) (any, error) {
	switch key {
	case "permissions":
		v := strings.ToLower(strings.TrimSpace(raw))
		if v != agent.PermissionAsk && v != agent.PermissionSkip {
			return nil, fmt.Errorf("permissions must be ask or skip")
		}
		return v, nil
	case "agents.disabled", "agents.order":
		v := strings.TrimSpace(raw)
		if v == "" || strings.EqualFold(v, "none") {
			return []string{}, nil
		}
		parts := strings.Split(v, ",")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
		return out, nil
	case "restore-all", "history-recall", "inline-images":
		return parseConfigBool(key, raw)
	case "chat-dir", "worktree-dir":
		v := strings.TrimSpace(raw)
		if strings.EqualFold(v, "default") || v == "" {
			return "default", nil
		}
		return filePath(v), nil
	case "worker-idle-minutes":
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || n < 0 {
			return nil, fmt.Errorf("worker-idle-minutes must be an integer >= 0")
		}
		return n, nil
	default:
		return raw, nil
	}
}

func applyUIConfigKey(raw map[string]any, key, val string, reset bool) error {
	switch key {
	case "default-session-view":
		if reset {
			delete(raw, "defaultSessionView")
			return nil
		}
		v := strings.ToLower(strings.TrimSpace(val))
		if v != "terminal" && v != "chat" {
			return fmt.Errorf("default-session-view must be terminal or chat")
		}
		setOrDeleteUI(raw, "defaultSessionView", v, v == "terminal")
		return nil
	case "auto-save-idle-sec":
		if reset {
			delete(raw, "autoSaveIdleSec")
			return nil
		}
		n, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil || !slices.Contains(validAutoSaveIdleSecs, n) {
			return fmt.Errorf("auto-save-idle-sec must be one of 1, 3, 5, 15")
		}
		setOrDeleteUI(raw, "autoSaveIdleSec", n, n == 3)
		return nil
	}

	// 其余 ui 层键全部为布尔开关；inverted=true 表示 ui.json 存的是反向 *Off/*Hidden 字段。
	type boolSpec struct {
		field      string
		defaultVal bool
		inverted   bool
	}
	bools := map[string]boolSpec{
		"close-confirm":      {"closeNoConfirm", true, true},
		"notify":             {"notifyOff", true, true},
		"badge":              {"badgeOff", true, true},
		"auto-save":          {"autoSave", false, false},
		"auto-save-blur":     {"autoSaveBlurOff", true, true},
		"auto-save-idle":     {"autoSaveIdleOff", true, true},
		"copy-on-select":     {"termCopyOnSelect", false, false},
		"link-click-opens":   {"linkClickOpens", false, false},
		"link-swap-system":   {"linkSwapSystem", false, false},
		"project-meta":       {"projectMetaHidden", true, true},
		"workspace-meta":     {"workspaceMetaHidden", true, true},
		"files-panel-shared": {"filesPanelShared", false, false},
		"git-in-tab-bar":     {"gitInTabBar", false, false},
		"double-shift":       {"doubleShift", false, false},
	}
	bs, ok := bools[key]
	if !ok {
		return fmt.Errorf("unknown ui config key %q", key)
	}
	if reset {
		delete(raw, bs.field)
		return nil
	}
	b, err := parseConfigBool(key, val)
	if err != nil {
		return err
	}
	stored := b
	if bs.inverted {
		stored = !b
	}
	setOrDeleteUI(raw, bs.field, stored, b == bs.defaultVal)
	return nil
}
