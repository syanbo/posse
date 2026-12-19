package skills

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type opencodeMCPEntry struct {
	Type        string            `json:"type"`
	Command     []string          `json:"command"`
	URL         string            `json:"url"`
	Environment map[string]string `json:"environment"`
	Env         map[string]string `json:"env"`
	Headers     map[string]string `json:"headers"`
	Enabled     *bool             `json:"enabled"`
}

func opencodeConfigDir(home string) string {
	userHome, _ := os.UserHomeDir()
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" && (home == "" || filepath.Clean(home) == filepath.Clean(userHome)) {
		return filepath.Join(xdg, "opencode")
	}
	return filepath.Join(home, ".config", "opencode")
}

// readOpenCodeMCP 读取用户全局 ~/.config/opencode/opencode.json(c) 及工作区 dir 下的
// opencode.json(c) / .opencode/opencode.json(c) 中配置的 MCP 服务（项目级覆盖用户级），
// 兼容 v2 的 mcp.servers 嵌套写法与 v1 的 mcp 直接映射写法。
func readOpenCodeMCP(home, dir string) map[string]MCPDef {
	var files []string
	cfgDir := opencodeConfigDir(home)
	files = append(files,
		filepath.Join(cfgDir, "opencode.json"),
		filepath.Join(cfgDir, "opencode.jsonc"),
	)
	if dir = strings.TrimSpace(dir); dir != "" {
		files = append(files,
			filepath.Join(dir, "opencode.json"),
			filepath.Join(dir, "opencode.jsonc"),
			filepath.Join(dir, ".opencode", "opencode.json"),
			filepath.Join(dir, ".opencode", "opencode.jsonc"),
		)
	}
	var out map[string]MCPDef
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var root struct {
			MCP map[string]json.RawMessage `json:"mcp"`
		}
		if json.Unmarshal(stripOpenCodeJSONC(raw), &root) != nil || len(root.MCP) == 0 {
			continue
		}
		entries := root.MCP
		if srvRaw, ok := root.MCP["servers"]; ok {
			var maybeEntry opencodeMCPEntry
			isSingleEntry := json.Unmarshal(srvRaw, &maybeEntry) == nil &&
				(len(maybeEntry.Command) > 0 || strings.TrimSpace(maybeEntry.URL) != "" || strings.TrimSpace(maybeEntry.Type) != "")
			if !isSingleEntry {
				var nested map[string]json.RawMessage
				if json.Unmarshal(srvRaw, &nested) == nil && len(nested) > 0 {
					entries = nested
				}
			}
		}
		if out == nil {
			out = make(map[string]MCPDef, len(entries))
		}
		for sname, sraw := range entries {
			if sname == "" {
				continue
			}
			var e opencodeMCPEntry
			if json.Unmarshal(sraw, &e) != nil {
				continue
			}
			if len(e.Command) == 0 && strings.TrimSpace(e.URL) == "" {
				// 项目级仅覆写 enabled（例如 {"enabled": false}）时沿用上层定义
				if e.Enabled != nil {
					if prev, exists := out[sname]; exists {
						prev.Disabled = !*e.Enabled
						prev.File = file
						out[sname] = prev
					}
				}
				continue
			}
			d := MCPDef{Agent: OpenCode, File: file}
			if e.Enabled != nil && !*e.Enabled {
				d.Disabled = true
			}
			switch {
			case len(e.Command) > 0:
				d.Transport = "stdio"
				d.Command = e.Command[0]
				if len(e.Command) > 1 {
					d.Args = append([]string(nil), e.Command[1:]...)
				}
			case strings.TrimSpace(e.URL) != "":
				d.Transport = "http"
				if strings.EqualFold(e.Type, "sse") {
					d.Transport = "sse"
				}
				d.URL = strings.TrimSpace(e.URL)
			default:
				continue
			}
			envMap := e.Environment
			if len(envMap) == 0 {
				envMap = e.Env
			}
			for k := range envMap {
				d.EnvKeys = append(d.EnvKeys, k)
			}
			slices.Sort(d.EnvKeys)
			for k := range e.Headers {
				d.HeaderKeys = append(d.HeaderKeys, k)
			}
			slices.Sort(d.HeaderKeys)
			out[sname] = d
		}
	}
	return out
}

func stripOpenCodeJSONC(src []byte) []byte {
	var out bytes.Buffer
	out.Grow(len(src))
	inStr, esc := false, false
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
	cleaned := out.Bytes()
	var final bytes.Buffer
	final.Grow(len(cleaned))
	inStr, esc = false, false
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
