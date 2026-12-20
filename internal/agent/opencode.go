package agent

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	opencodeHookDirName   = ".posse-opencode-hooks"
	opencodeNotesFileName = ".posse-opencode-notes.md"
	opencodeRolesDirName  = ".posse-opencode-roles"
)

// OpenCodeConfigDir 返回 OpenCode 的全局配置目录（homeDir 为默认主目录时优先遵循 XDG_CONFIG_HOME）。
func OpenCodeConfigDir(homeDir string) string {
	userHome, _ := os.UserHomeDir()
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" && (homeDir == "" || filepath.Clean(homeDir) == filepath.Clean(userHome)) {
		return filepath.Join(xdg, "opencode")
	}
	return filepath.Join(homeDir, ".config", "opencode")
}

// OpenCodeDataDir 返回 OpenCode 的本地数据目录（homeDir 为默认主目录时优先遵循 XDG_DATA_HOME）。
func OpenCodeDataDir(homeDir string) string {
	userHome, _ := os.UserHomeDir()
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" && (homeDir == "" || filepath.Clean(homeDir) == filepath.Clean(userHome)) {
		return filepath.Join(xdg, "opencode")
	}
	return filepath.Join(homeDir, ".local", "share", "opencode")
}

// OpenCodeDBPath 返回 OpenCode SQLite 主库路径（优先遵循 OPENCODE_DB）。
func OpenCodeDBPath(homeDir string) string {
	if p := strings.TrimSpace(os.Getenv("OPENCODE_DB")); p != "" {
		return p
	}
	return filepath.Join(OpenCodeDataDir(homeDir), "opencode.db")
}

// OpenCodeHookDir 是 Posse 通过 OPENCODE_CONFIG_CONTENT.plugins 注入的会话级插件目录，
// 不修改用户全局 ~/.config/opencode/。
func OpenCodeHookDir(home string) string { return filepath.Join(home, opencodeHookDirName) }

// SplitOpenCodeModelVariant 将 OpenCode 2 的 provider/model#variant 拆为基础模型与思考档位。
func SplitOpenCodeModelVariant(id string) (base, variant string, ok bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", "", false
	}
	b, v, has := strings.Cut(id, "#")
	if !has {
		return id, "", false
	}
	b = strings.TrimSpace(b)
	v = strings.ToLower(strings.TrimSpace(v))
	if b == "" || v == "" {
		return id, "", false
	}
	return b, v, true
}

// JoinOpenCodeModelVariant 拼接基础模型 ID 与可选 variant（provider/model#variant）。
func JoinOpenCodeModelVariant(base, variant string) string {
	base = strings.TrimSpace(base)
	variant = strings.ToLower(strings.TrimSpace(variant))
	if base == "" {
		return ""
	}
	if b, v, ok := SplitOpenCodeModelVariant(base); ok {
		if variant == "" {
			return b + "#" + v
		}
		return b + "#" + variant
	}
	if variant == "" {
		return base
	}
	return base + "#" + variant
}

// newOpenCodeSessionID 生成与 OpenCode 兼容的会话 ID（ses_ 前缀 + 24 位 base62）。
func newOpenCodeSessionID() string {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	var b [24]byte
	_, _ = rand.Read(b[:])
	var sb strings.Builder
	sb.Grow(4 + len(b))
	sb.WriteString("ses_")
	for _, x := range b {
		sb.WriteByte(alphabet[int(x)%len(alphabet)])
	}
	return sb.String()
}

// EnsureOpenCodeHooks 写出或刷新 Posse 专用的 OpenCode 会话级状态上报插件目录。
func (l Launcher) EnsureOpenCodeHooks() error {
	_, err := l.writeOpenCodeHooks()
	return err
}

func (l Launcher) writeOpenCodeHooks() (string, error) {
	if l.Exe == "" || l.Home == "" {
		return "", nil
	}
	dir := OpenCodeHookDir(l.Home)
	pkg := []byte("{\n  \"name\": \"posse-opencode-hooks\",\n  \"type\": \"module\",\n  \"exports\": {\n    \"./server\": \"./index.js\"\n  }\n}\n")
	if err := writeIfChanged(filepath.Join(dir, "package.json"), pkg); err != nil {
		return "", err
	}
	exeJSON, err := json.Marshal(l.Exe)
	if err != nil {
		return "", err
	}
	src := strings.ReplaceAll(opencodePluginTemplate, "__POSSE_EXE__", string(exeJSON))
	if err := writeIfChanged(filepath.Join(dir, "index.js"), []byte(src)); err != nil {
		return "", err
	}
	return dir, nil
}

func (l Launcher) writeOpenCodeNotes() (string, error) {
	if l.Home == "" {
		return "", nil
	}
	path := filepath.Join(l.Home, opencodeNotesFileName)
	if err := writeIfChanged(path, []byte(notesHint+"\n")); err != nil {
		return "", err
	}
	return path, nil
}

func (l Launcher) writeOpenCodeRoleBrief(brief string) (string, error) {
	brief = strings.TrimSpace(brief)
	if l.Home == "" || brief == "" {
		return "", nil
	}
	sum := sha256.Sum256([]byte(brief))
	name := hex.EncodeToString(sum[:8]) + ".md"
	path := filepath.Join(l.Home, opencodeRolesDirName, name)
	if err := writeIfChanged(path, []byte(brief+"\n")); err != nil {
		return "", err
	}
	return path, nil
}

// opencodeCommandParts 构造 OpenCode 的启动/恢复命令前缀：
// 通过 OPENCODE_CONFIG_CONTENT 无侵入注入 Posse 状态插件、模型（provider/model#variant）与 instructions，
// 并加 --standalone 与 --session 隔离进程与预分配会话 ID。
func (l Launcher) opencodeCommandParts(sessionID string, m Model) ([]string, error) {
	hookDir, err := l.writeOpenCodeHooks()
	if err != nil {
		return nil, err
	}
	var instructions []string
	if notesPath, err := l.writeOpenCodeNotes(); err == nil && notesPath != "" {
		instructions = append(instructions, notesPath)
	}
	if rolePath, err := l.writeOpenCodeRoleBrief(m.RoleBrief); err != nil {
		return nil, err
	} else if rolePath != "" {
		instructions = append(instructions, rolePath)
	}
	modelSpec := JoinOpenCodeModelVariant(m.Name, m.Effort)
	cfgJSON, err := BuildOpenCodeConfigContent("", hookDir, modelSpec, instructions)
	if err != nil {
		return nil, err
	}
	var parts []string
	if cfgJSON != "" {
		parts = append(parts, "OPENCODE_CONFIG_CONTENT="+Quote(cfgJSON))
	}
	parts = append(parts, "opencode", "--standalone", "--session", Quote(sessionID))
	return parts, nil
}

// fileURI 将本地绝对路径转为 OpenCode plugins 接受的 file:// 目录 URI。
func fileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
}

// BuildOpenCodeConfigContent 构造传给 OPENCODE_CONFIG_CONTENT 的 JSON，
// 若 existing 已有合法 JSON 配置则合并保留用户字段，仅追加 Posse 插件、指令与显式模型覆盖。
func BuildOpenCodeConfigContent(existing, hookDir, modelSpec string, instructions []string) (string, error) {
	doc := map[string]any{}
	if s := strings.TrimSpace(existing); s != "" {
		var parsed map[string]any
		if json.Unmarshal([]byte(s), &parsed) == nil && parsed != nil {
			doc = parsed
		}
	}
	if hookDir != "" {
		uri := fileURI(hookDir)
		var plugins []any
		seen := false
		if raw, ok := doc["plugins"].([]any); ok {
			for _, item := range raw {
				plugins = append(plugins, item)
				if str, ok := item.(string); ok && str == uri {
					seen = true
				}
			}
		}
		if !seen {
			plugins = append(plugins, uri)
		}
		doc["plugins"] = plugins
	}
	if modelSpec = strings.TrimSpace(modelSpec); modelSpec != "" {
		doc["model"] = modelSpec
	}
	if len(instructions) > 0 {
		var list []any
		seen := map[string]bool{}
		if raw, ok := doc["instructions"].([]any); ok {
			for _, item := range raw {
				list = append(list, item)
				if str, ok := item.(string); ok {
					seen[str] = true
				}
			}
		}
		for _, p := range instructions {
			p = strings.TrimSpace(p)
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			list = append(list, p)
		}
		if len(list) > 0 {
			doc["instructions"] = list
		}
	}
	if len(doc) == 0 {
		return "", nil
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// OpenCodeModelMeta 是从 opencode.db 的 models-dev catalog 中解析出的模型元信息。
type OpenCodeModelMeta struct {
	Name         string
	Variants     []string
	ContextLimit int
}

// ParseOpenCodeCatalogKV 解析 opencode.db kv 表中 models-dev:vN:catalog 的值（含 gzip+base64 base 字段），
// 返回 "providerID/modelID" -> 元信息映射。
func ParseOpenCodeCatalogKV(raw []byte) map[string]OpenCodeModelMeta {
	if len(raw) == 0 {
		return nil
	}
	var env struct {
		Base string `json:"base"`
	}
	if json.Unmarshal(raw, &env) != nil || env.Base == "" {
		return nil
	}
	gzBytes, err := base64.StdEncoding.DecodeString(env.Base)
	if err != nil {
		return nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(gzBytes))
	if err != nil {
		return nil
	}
	defer zr.Close()
	body, err := io.ReadAll(zr)
	if err != nil {
		return nil
	}
	var providers []struct {
		Info struct {
			ID string `json:"id"`
		} `json:"info"`
		Models []struct {
			ID         string `json:"id"`
			ModelID    string `json:"modelID"`
			ProviderID string `json:"providerID"`
			Name       string `json:"name"`
			Variants   []struct {
				ID string `json:"id"`
			} `json:"variants"`
			Limit struct {
				Context int `json:"context"`
			} `json:"limit"`
		} `json:"models"`
	}
	if json.Unmarshal(body, &providers) != nil {
		return nil
	}
	out := make(map[string]OpenCodeModelMeta, 256)
	for _, p := range providers {
		pid := strings.TrimSpace(p.Info.ID)
		for _, m := range p.Models {
			mp := strings.TrimSpace(m.ProviderID)
			if mp == "" {
				mp = pid
			}
			mid := strings.TrimSpace(m.ID)
			if mid == "" {
				mid = strings.TrimSpace(m.ModelID)
			}
			if mp == "" || mid == "" {
				continue
			}
			var variants []string
			for _, v := range m.Variants {
				id := strings.ToLower(strings.TrimSpace(v.ID))
				if id != "" && !slices.Contains(variants, id) {
					variants = append(variants, id)
				}
			}
			sortEfforts(variants)
			out[mp+"/"+mid] = OpenCodeModelMeta{
				Name:         strings.TrimSpace(m.Name),
				Variants:     variants,
				ContextLimit: m.Limit.Context,
			}
		}
	}
	return out
}

// LookupOpenCodeCatalogMeta 按完整 "provider/model" 查 models-dev catalog 元信息；
// OpenCode 的订阅 provider（如 google-ai-plan/*）在 catalog 中常挂在基名 provider（如 google/*）下，
// 精确未命中时先按 provider 前缀基名查，再按裸 modelID 做确定性回退匹配。
func LookupOpenCodeCatalogMeta(catalog map[string]OpenCodeModelMeta, id string) (OpenCodeModelMeta, bool) {
	if len(catalog) == 0 || id == "" {
		return OpenCodeModelMeta{}, false
	}
	if meta, ok := catalog[id]; ok {
		return meta, true
	}
	prov, mid, hasSlash := strings.Cut(id, "/")
	if !hasSlash {
		mid = strings.TrimSpace(id)
	}
	if mid == "" {
		return OpenCodeModelMeta{}, false
	}
	if hasSlash {
		if baseProv, _, ok := strings.Cut(prov, "-"); ok && baseProv != "" {
			if meta, ok := catalog[baseProv+"/"+mid]; ok {
				return meta, true
			}
		}
	}
	for _, pref := range []string{"google", "anthropic", "openai", "opencode", "google-vertex"} {
		if meta, ok := catalog[pref+"/"+mid]; ok {
			return meta, true
		}
	}
	suffix := "/" + mid
	bestKey := ""
	var best OpenCodeModelMeta
	bestScore := -1
	for k, v := range catalog {
		if !strings.HasSuffix(k, suffix) {
			continue
		}
		score := 0
		if v.ContextLimit > 0 {
			score += 2
		}
		if len(v.Variants) > 0 {
			score += 2
		}
		if v.Name != "" {
			score++
		}
		if score > bestScore || (score == bestScore && (bestKey == "" || k < bestKey)) {
			bestKey = k
			best = v
			bestScore = score
		}
	}
	if bestKey != "" {
		return best, true
	}
	return OpenCodeModelMeta{}, false
}

// ReadOpenCodeDefaultModel 读取用户全局 opencode.json / opencode.jsonc 中配置的默认模型与 variant。
func ReadOpenCodeDefaultModel(configDir string) (model, effort string) {
	if configDir == "" {
		return "", ""
	}
	for _, name := range []string{"opencode.json", "opencode.jsonc"} {
		b, err := os.ReadFile(filepath.Join(configDir, name))
		if err != nil {
			continue
		}
		var doc struct {
			Model any `json:"model"`
		}
		if json.Unmarshal(stripJSONCComments(b), &doc) != nil || doc.Model == nil {
			continue
		}
		switch v := doc.Model.(type) {
		case string:
			if base, vr, ok := SplitOpenCodeModelVariant(v); ok {
				return base, vr
			}
			return strings.TrimSpace(v), ""
		case map[string]any:
			pid, _ := v["providerID"].(string)
			mid, _ := v["model"].(string)
			if mid == "" {
				mid, _ = v["id"].(string)
			}
			vr, _ := v["variant"].(string)
			if pid != "" && mid != "" {
				return strings.TrimSpace(pid) + "/" + strings.TrimSpace(mid), strings.ToLower(strings.TrimSpace(vr))
			}
		}
	}
	return "", ""
}

// stripJSONCComments 去除 JSONC 中的 // 与 /* */ 注释以及简单尾逗号，仅用于读取 opencode.jsonc。
func stripJSONCComments(src []byte) []byte {
	var out bytes.Buffer
	out.Grow(len(src))
	inStr := false
	esc := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		if inStr {
			out.WriteByte(c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			out.WriteByte(c)
			continue
		}
		if c == '/' && i+1 < len(src) {
			if src[i+1] == '/' {
				i += 2
				for i < len(src) && src[i] != '\n' {
					i++
				}
				if i < len(src) {
					out.WriteByte('\n')
				}
				continue
			}
			if src[i+1] == '*' {
				i += 2
				for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
					i++
				}
				i++
				continue
			}
		}
		out.WriteByte(c)
	}
	// 清理常见对象/数组尾逗号
	cleaned := out.Bytes()
	var final bytes.Buffer
	final.Grow(len(cleaned))
	inStr = false
	esc = false
	for i := 0; i < len(cleaned); i++ {
		c := cleaned[i]
		if inStr {
			final.WriteByte(c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			final.WriteByte(c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(cleaned) && (cleaned[j] == ' ' || cleaned[j] == '\t' || cleaned[j] == '\n' || cleaned[j] == '\r') {
				j++
			}
			if j < len(cleaned) && (cleaned[j] == '}' || cleaned[j] == ']') {
				continue
			}
		}
		final.WriteByte(c)
	}
	return final.Bytes()
}

// opencodePluginTemplate 是写入 $POSSE_HOME/.posse-opencode-hooks/index.js 的会话级插件：
// 同时兼容 OpenCode v2 setup(ctx) 与 v1 server(ctx)，仅在 POSSE_TERMINAL_ID 存在时将状态上报给 posse hook。
const opencodePluginTemplate = `import { spawn } from "node:child_process";

const POSSE_EXE = __POSSE_EXE__;
const MAX_REPLY_CHARS = 32768;
const HOOK_TIMEOUT_MS = 4000;

let queue = Promise.resolve();

function sendHook(eventName, payload) {
  if (!process.env.POSSE_TERMINAL_ID || !POSSE_EXE) return Promise.resolve();
  const body = JSON.stringify(payload || {});
  queue = queue
    .catch(() => {})
    .then(
      () =>
        new Promise((resolve) => {
          let settled = false;
          const finish = () => {
            if (!settled) {
              settled = true;
              resolve();
            }
          };
          try {
            const child = spawn(POSSE_EXE, ["hook", "opencode", eventName], {
              stdio: ["pipe", "ignore", "ignore"],
              env: process.env,
            });
            const timer = setTimeout(() => {
              try {
                child.kill("SIGKILL");
              } catch {}
              finish();
            }, HOOK_TIMEOUT_MS);
            if (timer.unref) timer.unref();
            child.on("error", () => {
              clearTimeout(timer);
              finish();
            });
            child.on("close", () => {
              clearTimeout(timer);
              finish();
            });
            child.stdin.on("error", () => {});
            child.stdin.end(body);
          } catch {
            finish();
          }
        })
    );
  return queue;
}

function capText(s) {
  if (typeof s !== "string") return "";
  return s.length > MAX_REPLY_CHARS ? s.slice(s.length - MAX_REPLY_CHARS) : s;
}

function toAskPayload(form) {
  const fields = Array.isArray(form?.fields) ? form.fields : [];
  const questions = fields.map((f) => ({
    header: f.title || form.title || "",
    question: f.description || f.title || form.title || "",
    options: (Array.isArray(f.options) ? f.options : []).map((o) => ({
      label: o.label || o.value || "",
      description: o.description || "",
    })),
    multiSelect: f.type === "multiselect",
  }));
  return { questions };
}

function toPermPayload(sessionID, data) {
  const toolName = data?.action || data?.permission || "permission";
  const resources = Array.isArray(data?.resources)
    ? data.resources
    : Array.isArray(data?.patterns)
      ? data.patterns
      : [];
  const toolInput = {};
  if (resources.length > 0) {
    toolInput.command = resources.join(" ");
  } else if (typeof data?.pattern === "string" && data.pattern) {
    toolInput.pattern = data.pattern;
  }
  const msg = typeof data?.message === "string" ? data.message : "";
  return {
    session_id: sessionID,
    tool_name: toolName,
    tool_input: toolInput,
    message: msg,
  };
}

async function setupV2(ctx) {
  const noop = async () => {};
  if (!process.env.POSSE_TERMINAL_ID) return noop;
  if (!ctx || typeof ctx.event?.subscribe !== "function") return noop;

  const rootCache = new Map();
  const busyRoots = new Set();
  const pendingBlockers = new Map(); // reqID -> rootID
  const lastReplyByRoot = new Map();
  const textByMsg = new Map();

  async function resolveRoot(sessionID) {
    if (!sessionID) return "";
    if (rootCache.has(sessionID)) return rootCache.get(sessionID);
    if (typeof ctx.session?.get !== "function") return sessionID;
    let cur = sessionID;
    const seen = new Set();
    for (let i = 0; i < 16 && cur && !seen.has(cur); i += 1) {
      seen.add(cur);
      const timerCtrl = new AbortController();
      const timer = setTimeout(() => timerCtrl.abort(), 2000);
      if (timer.unref) timer.unref();
      try {
        let info = null;
        try {
          info = await ctx.session.get({ sessionID: cur }, { signal: timerCtrl.signal });
        } catch {
          info = await ctx.session.get({ path: { id: cur } }, { signal: timerCtrl.signal });
        }
        const parent = info?.parentID || info?.data?.parentID || "";
        if (!parent) {
          for (const id of seen) rootCache.set(id, cur);
          return cur;
        }
        cur = parent;
      } catch {
        break;
      } finally {
        clearTimeout(timer);
      }
    }
    return sessionID;
  }

  function hasPendingBlocker(root) {
    for (const r of pendingBlockers.values()) {
      if (r === root) return true;
    }
    return false;
  }

  function clearRootBlockers(root) {
    for (const [k, r] of pendingBlockers.entries()) {
      if (r === root) pendingBlockers.delete(k);
    }
  }

  function clearRootText(root) {
    lastReplyByRoot.delete(root);
    clearRootBlockers(root);
    if (textByMsg.size > 64) textByMsg.clear();
  }

  const ctrl = new AbortController();
  let promptReg = null;
  if (typeof ctx.session?.hook === "function") {
    try {
      promptReg = await ctx.session.hook("prompt", async (props) => {
        const sid = props?.sessionID || "";
        if (!sid) return;
        const root = await resolveRoot(sid);
        if (root !== sid) return;
        lastReplyByRoot.delete(root);
        busyRoots.add(root);
        void sendHook("UserPromptSubmit", { session_id: root });
      });
    } catch {}
  }

  const loop = (async () => {
    for await (const ev of ctx.event.subscribe({ signal: ctrl.signal })) {
      if (ctrl.signal.aborted) break;
      const type = ev?.type || "";
      const data = ev?.data || {};
      const sid = data.sessionID || data.form?.sessionID || "";

      if (type === "session.created") {
        const id = data.sessionID || data.id || "";
        if (!id) continue;
        if (data.parentID) {
          rootCache.set(id, await resolveRoot(data.parentID));
          continue;
        }
        rootCache.set(id, id);
        void sendHook("SessionStart", { session_id: id });
        continue;
      }

      if (type === "permission.asked") {
        if (!sid) continue;
        const root = await resolveRoot(sid);
        if (data.id) pendingBlockers.set("perm:" + data.id, root);
        void sendHook("PermissionRequest", toPermPayload(root, data));
        continue;
      }

      if (type === "permission.replied") {
        const reqID = data.requestID || data.id || "";
        const root = pendingBlockers.get("perm:" + reqID) || (sid ? await resolveRoot(sid) : "");
        if (reqID) pendingBlockers.delete("perm:" + reqID);
        if (root && busyRoots.has(root) && !hasPendingBlocker(root)) {
          void sendHook("SessionBusy", { session_id: root });
        }
        continue;
      }

      if (type === "form.created") {
        const form = data.form;
        if (!form || !form.sessionID || form.sessionID === "global") continue;
        const root = await resolveRoot(form.sessionID);
        if (form.id) pendingBlockers.set("form:" + form.id, root);
        void sendHook("PreToolUse", {
          session_id: root,
          tool_name: "AskUserQuestion",
          tool_input: toAskPayload(form),
        });
        continue;
      }

      if (type === "form.replied" || type === "form.cancelled") {
        const reqID = data.id || data.requestID || "";
        const root = pendingBlockers.get("form:" + reqID) || (sid ? await resolveRoot(sid) : "");
        if (reqID) pendingBlockers.delete("form:" + reqID);
        if (root && busyRoots.has(root) && !hasPendingBlocker(root)) {
          void sendHook("SessionBusy", { session_id: root });
        }
        continue;
      }

      if (!sid) continue;
      const root = await resolveRoot(sid);
      if (root !== sid) continue;

      if (type === "session.execution.started") {
        clearRootText(root);
        busyRoots.add(root);
        void sendHook("SessionBusy", { session_id: root });
      } else if (type === "session.text.started") {
        if (data.assistantMessageID) textByMsg.set(data.assistantMessageID, "");
      } else if (type === "session.text.delta") {
        const mid = data.assistantMessageID;
        if (mid && typeof data.delta === "string") {
          textByMsg.set(mid, capText((textByMsg.get(mid) || "") + data.delta));
        }
      } else if (type === "session.text.ended") {
        const mid = data.assistantMessageID;
        const text = typeof data.text === "string" ? data.text : textByMsg.get(mid) || "";
        if (mid) textByMsg.delete(mid);
        if (text) lastReplyByRoot.set(root, capText(text));
      } else if (type === "session.execution.succeeded") {
        busyRoots.delete(root);
        const reply = lastReplyByRoot.get(root) || "";
        clearRootText(root);
        void sendHook("Stop", { session_id: root, last_assistant_message: reply });
      } else if (type === "session.execution.failed") {
        busyRoots.delete(root);
        clearRootText(root);
        const errText =
          (typeof data.error?.message === "string" && data.error.message) ||
          (typeof data.error?.type === "string" && data.error.type) ||
          (typeof data.error === "string" ? data.error : "");
        void sendHook("StopFailure", { session_id: root, error: errText });
      } else if (type === "session.execution.interrupted") {
        busyRoots.delete(root);
        clearRootText(root);
        const reason = typeof data.reason === "string" ? data.reason : "";
        void sendHook("Stop", reason ? { session_id: root, reason } : { session_id: root });
      }
    }
  })().catch(() => {});

  // Resuming an existing session (--session) does not emit session.created; send SessionStart on first load so StatusStarting transitions to ready.
  // Deduplicate on globalThis so hot reloads do not reset an in-flight turn to idle.
  if (!globalThis.__posseOpencodeStarted) {
    globalThis.__posseOpencodeStarted = true;
    void sendHook("SessionStart", {});
  }

  return async () => {
    ctrl.abort();
    try {
      await promptReg?.dispose?.();
    } catch {}
    try {
      await loop;
    } catch {}
    await queue.catch(() => {});
  };
}

async function serverV1(ctx) {
  if (!process.env.POSSE_TERMINAL_ID) return {};
  const client = ctx?.client;
  const rootCache = new Map();
  const busyRoots = new Set();
  const msgRoles = new Map();
  const lastReplyByRoot = new Map();

  async function resolveRoot(sessionID) {
    if (!sessionID) return "";
    if (rootCache.has(sessionID)) return rootCache.get(sessionID);
    if (typeof client?.session?.get !== "function") return sessionID;
    let cur = sessionID;
    const seen = new Set();
    for (let i = 0; i < 16 && cur && !seen.has(cur); i += 1) {
      seen.add(cur);
      try {
        const res = await client.session.get({ path: { id: cur } });
        const parent = res?.data?.parentID || "";
        if (!parent) {
          for (const id of seen) rootCache.set(id, cur);
          return cur;
        }
        cur = parent;
      } catch {
        break;
      }
    }
    return sessionID;
  }

  return {
    event: async ({ event }) => {
      if (!event?.type) return;
      const props = event.properties || {};
      if (event.type === "message.updated" && props.info?.id && props.info?.role) {
        msgRoles.set(props.info.id, props.info.role);
        return;
      }
      if (event.type === "session.created") {
        const info = props.info;
        if (!info?.id || info.parentID) return;
        rootCache.set(info.id, info.id);
        void sendHook("SessionStart", { session_id: info.id });
        return;
      }
      const sid = props.sessionID || props.part?.sessionID || "";
      if (!sid) return;
      const root = await resolveRoot(sid);
      if (event.type === "permission.asked") {
        void sendHook("PermissionRequest", toPermPayload(root, props));
        return;
      }
      if (event.type === "question.asked") {
        void sendHook("PreToolUse", {
          session_id: root,
          tool_name: "AskUserQuestion",
          tool_input: { questions: Array.isArray(props.questions) ? props.questions : [] },
        });
        return;
      }
      if (
        event.type === "permission.replied" ||
        event.type === "question.replied" ||
        event.type === "question.rejected"
      ) {
        if (busyRoots.has(root)) void sendHook("SessionBusy", { session_id: root });
        return;
      }
      if (root !== sid) return;
      if (event.type === "message.part.updated") {
        const part = props.part;
        if (part?.type === "text" && !part.synthetic && part.text) {
          if (msgRoles.get(part.messageID) === "assistant") {
            lastReplyByRoot.set(root, capText(part.text));
          }
        }
        return;
      }
      const st = props.status?.type || "";
      if (st === "busy" || st === "retry") {
        busyRoots.add(root);
        void sendHook("SessionBusy", { session_id: root });
      } else if (event.type === "session.idle" || st === "idle") {
        busyRoots.delete(root);
        const reply = lastReplyByRoot.get(root) || "";
        lastReplyByRoot.delete(root);
        void sendHook("Stop", { session_id: root, last_assistant_message: reply });
      }
    },
  };
}

export default {
  id: "posse-opencode-hooks",
  server: serverV1,
  setup: setupV2,
};
`
