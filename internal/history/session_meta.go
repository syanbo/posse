package history

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"posse/internal/agent"
)

// SessionLiveMeta 保存从会话记录末尾提取的实时模型、思考深度与观察到的权限子模式。
type SessionLiveMeta struct {
	Model          string
	Effort         string
	PermissionMode string
}

// ReadSessionLiveMeta 从会话记录末尾提取最新模型、思考深度与观察到的权限模式，
// 供对话视图底栏在用户执行 /model、/effort 或切换子模式后及时同步，避免只停留在启动时模型。
func ReadSessionLiveMeta(agentName, path string) SessionLiveMeta {
	if path == "" {
		return SessionLiveMeta{}
	}
	if db, id, ok := OpenCodeSource(path); ok {
		return readOpenCodeLiveMeta(db, id)
	}
	switch agentName {
	case "claude":
		return readClaudeLiveMeta(path)
	case "codex":
		return readCodexLiveMeta(path)
	case "antigravity":
		return readAntigravityLiveMeta(path)
	case "grok":
		return readGrokLiveMeta(path)
	default:
		return SessionLiveMeta{}
	}
}

func scanTailLines(path string, visit func(line []byte) (done bool)) {
	f, end, err := openScanFile(path, os.Open)
	if err != nil {
		return
	}
	defer f.Close()
	var tail []byte
	for read := int64(0); end > 0 && read < contextLimit; {
		n := min(int64(contextChunk), end)
		buf := make([]byte, n, int(n)+len(tail))
		if _, err := f.ReadAt(buf, end-n); err != nil && err != io.EOF {
			return
		}
		end -= n
		read += n
		buf = append(buf, tail...)
		first := 0
		if end > 0 {
			i := bytes.IndexByte(buf, '\n')
			if i < 0 {
				tail = buf
				continue
			}
			first = i + 1
		}
		tail = buf[:first]
		lines := buf[first:]
		for len(lines) > 0 {
			i := bytes.LastIndexByte(bytes.TrimRight(lines, "\n"), '\n')
			line := lines[i+1:]
			lines = lines[:i+1]
			if visit(line) {
				return
			}
		}
	}
}

func readClaudeLiveMeta(path string) SessionLiveMeta {
	var out SessionLiveMeta
	var gotModel, gotPerm bool
	scanTailLines(path, func(line []byte) bool {
		if !bytes.Contains(line, []byte(`"model"`)) && !bytes.Contains(line, []byte(`"permissionMode"`)) {
			return false
		}
		var rec struct {
			Type           string `json:"type"`
			IsSidechain    bool   `json:"isSidechain"`
			Effort         string `json:"effort"`
			PermissionMode string `json:"permissionMode"`
			Message        struct {
				Model string `json:"model"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.IsSidechain {
			return false
		}
		if !gotPerm && strings.TrimSpace(rec.PermissionMode) != "" {
			out.PermissionMode = strings.TrimSpace(rec.PermissionMode)
			gotPerm = true
		}
		if !gotModel && rec.Type == "assistant" {
			m := strings.TrimSpace(rec.Message.Model)
			if m != "" && m != "<synthetic>" {
				out.Model = m
				out.Effort = strings.ToLower(strings.TrimSpace(rec.Effort))
				gotModel = true
			}
		}
		return gotModel && gotPerm
	})
	return out
}

func readCodexLiveMeta(path string) SessionLiveMeta {
	var out SessionLiveMeta
	scanTailLines(path, func(line []byte) bool {
		if !bytes.Contains(line, []byte(`"turn_context"`)) {
			return false
		}
		var rec struct {
			Type    string `json:"type"`
			Payload struct {
				Model             string `json:"model"`
				Effort            string `json:"effort"`
				ApprovalPolicy    string `json:"approval_policy"`
				CollaborationMode *struct {
					Settings *struct {
						Model           string `json:"model"`
						ReasoningEffort string `json:"reasoning_effort"`
					} `json:"settings"`
				} `json:"collaboration_mode"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.Type != "turn_context" {
			return false
		}
		model := strings.TrimSpace(rec.Payload.Model)
		effort := strings.ToLower(strings.TrimSpace(rec.Payload.Effort))
		if rec.Payload.CollaborationMode != nil && rec.Payload.CollaborationMode.Settings != nil {
			if model == "" {
				model = strings.TrimSpace(rec.Payload.CollaborationMode.Settings.Model)
			}
			if effort == "" {
				effort = strings.ToLower(strings.TrimSpace(rec.Payload.CollaborationMode.Settings.ReasoningEffort))
			}
		}
		if model == "" && effort == "" {
			return false
		}
		out.Model = model
		out.Effort = effort
		return true
	})
	return out
}

func readAntigravityLiveMeta(path string) SessionLiveMeta {
	var out SessionLiveMeta
	scanTailLines(path, func(line []byte) bool {
		if !bytes.Contains(line, []byte(`"PLANNER_RESPONSE"`)) {
			return false
		}
		var rec struct {
			Type  string `json:"type"`
			Model string `json:"model"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.Type != "PLANNER_RESPONSE" {
			return false
		}
		raw := strings.TrimSpace(rec.Model)
		if raw == "" {
			return false
		}
		norm := agent.NormalizeResumeModel("antigravity", raw, "", nil)
		out.Model = norm.Name
		out.Effort = norm.Effort
		return out.Model != ""
	})
	return out
}

func readGrokLiveMeta(path string) SessionLiveMeta {
	// Grok host-native 会话的 transcript 在 ~/.grok/agent-host/projects/<proj>/agent-transcripts/<sid>/<sid>.jsonl，
	// 而 grok-session-model / grok-session-effort 落在 ~/.grok/agent-host/sessions/<sid>/，两处依次查找。
	dirs := []string{filepath.Dir(path)}
	if metaDir := grokHostMetaDirFromTranscript(path); metaDir != "" && metaDir != dirs[0] {
		dirs = append(dirs, metaDir)
	}
	for _, dir := range dirs {
		var model, effort string
		if m := cursorStoreModel(filepath.Join(dir, "store.db")); m != "" {
			model = m
		} else if raw, err := os.ReadFile(filepath.Join(dir, "grok-session-model")); err == nil {
			model = strings.TrimSpace(string(raw))
		}
		if raw, err := os.ReadFile(filepath.Join(dir, "grok-session-effort")); err == nil {
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			effModel := ""
			if len(lines) >= 1 {
				effModel = strings.TrimSpace(lines[0])
			}
			if model == "" && effModel != "" {
				model = effModel
			}
			if len(lines) >= 2 && (model == "" || effModel == "" || strings.EqualFold(effModel, model)) {
				effort = strings.ToLower(strings.TrimSpace(lines[1]))
			}
		}
		if model != "" || effort != "" {
			return SessionLiveMeta{Model: model, Effort: effort}
		}
	}
	return SessionLiveMeta{}
}

func grokHostMetaDirFromTranscript(path string) string {
	clean := filepath.Clean(path)
	stem := strings.TrimSuffix(filepath.Base(clean), filepath.Ext(clean))
	if stem == "" {
		return ""
	}
	sep := string(filepath.Separator)
	marker := sep + "agent-host" + sep + "projects" + sep
	i := strings.Index(clean, marker)
	if i < 0 {
		return ""
	}
	hostRoot := clean[:i+len(sep+"agent-host")]
	return filepath.Join(hostRoot, "sessions", stem)
}

func readOpenCodeLiveMeta(dbPath, sessionID string) SessionLiveMeta {
	db, err := openSQLiteRO(dbPath, 300)
	if err != nil {
		return SessionLiveMeta{}
	}
	defer db.Close()
	var lastData string
	if err := db.QueryRow(`
		SELECT data FROM session_message
		WHERE session_id=? AND type='assistant' AND json_extract(data, '$.model') IS NOT NULL
		ORDER BY seq DESC LIMIT 1
	`, sessionID).Scan(&lastData); err == nil && lastData != "" {
		var m struct {
			Model opencodeModelSpec `json:"model"`
		}
		if json.Unmarshal([]byte(lastData), &m) == nil && m.Model.ID != "" {
			model, effort := parseOpenCodeModelJSON(mustMarshalModel(m.Model))
			if model != "" {
				return SessionLiveMeta{Model: model, Effort: effort}
			}
		}
	}
	var modelJSON string
	if err := db.QueryRow(`SELECT COALESCE(model,'') FROM session_v2 WHERE id=?`, sessionID).Scan(&modelJSON); err == nil && modelJSON != "" {
		model, effort := parseOpenCodeModelJSON(modelJSON)
		return SessionLiveMeta{Model: model, Effort: effort}
	}
	return SessionLiveMeta{}
}
