package history

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// GrokContextCategory 表示 Grok session.sqlite 最新根快照中的单个上下文类别。
type GrokContextCategory struct {
	ID     string
	Name   string
	Tokens int
	Chars  int
}

// GrokContextUsage 保存从 Grok agent-host session.sqlite 根 protobuf 快照解析的实时上下文窗口占用与分项。
type GrokContextUsage struct {
	Context
	Categories []GrokContextCategory
}

const defaultGrokAutoCompactPercent = 85

// GrokSessionDBPath 定位 Grok agent-host 会话对应的 session.sqlite 文件路径；找不到时返回空串。
func GrokSessionDBPath(home, sessionID, transcriptPath string) string {
	candidates := make([]string, 0, 4)
	add := func(p string) {
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		for _, prev := range candidates {
			if prev == clean {
				return
			}
		}
		candidates = append(candidates, clean)
	}
	if transcriptPath != "" {
		if filepath.Base(transcriptPath) == "session.sqlite" {
			add(transcriptPath)
		} else {
			add(filepath.Join(filepath.Dir(transcriptPath), "session.sqlite"))
		}
		if metaDir := grokHostMetaDirFromTranscript(transcriptPath); metaDir != "" {
			add(filepath.Join(metaDir, "session.sqlite"))
		}
	}
	if sessionID != "" {
		gHome := grokDataRoot(home)
		if gHome != "" {
			add(filepath.Join(gHome, "agent-host", "sessions", sessionID, "session.sqlite"))
		}
	}
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	return ""
}

func grokDataRoot(home string) string {
	if env := strings.TrimSpace(os.Getenv("GROK_HOME")); env != "" && filepath.IsAbs(env) && home == "" {
		return env
	}
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
	}
	return filepath.Join(home, ".grok")
}

// GrokSessionDBStamp 返回 Grok session.sqlite（含 -wal）的变更戳，用于上下文缓存失效判断。
func GrokSessionDBStamp(home, sessionID, transcriptPath string) string {
	dbPath := GrokSessionDBPath(home, sessionID, transcriptPath)
	if dbPath == "" {
		return ""
	}
	return cursorDBStamp(dbPath)
}

// GrokAutoCompactThresholdPercent 读取 ~/.grok/config.toml 中 [session] auto_compact_threshold_percent，
// 未配置时返回 Grok 官方默认值 85。
func GrokAutoCompactThresholdPercent(home string) int {
	gHome := grokDataRoot(home)
	if gHome == "" {
		return defaultGrokAutoCompactPercent
	}
	raw, err := os.ReadFile(filepath.Join(gHome, "config.toml"))
	if err != nil {
		return defaultGrokAutoCompactPercent
	}
	inSession := false
	for _, line := range strings.Split(string(raw), "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sec := strings.TrimSpace(line[1 : len(line)-1])
			inSession = sec == "session"
			continue
		}
		if !inSession {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != "auto_compact_threshold_percent" {
			continue
		}
		v = strings.TrimSpace(strings.Trim(v, `"'`))
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n < 100 {
			return n
		}
	}
	return defaultGrokAutoCompactPercent
}

// ReadGrokContextUsage 以只读方式读取 Grok session.sqlite 最新根快照（latestRootBlobIdHex）中的原生上下文明细。
// 与 usage.json 跨轮累计值不同，根快照 field 5 记录的是当前上下文窗口的真实占用与 8 项分类 token。
func ReadGrokContextUsage(home, sessionID, transcriptPath string) (GrokContextUsage, bool) {
	dbPath := GrokSessionDBPath(home, sessionID, transcriptPath)
	if dbPath == "" {
		return GrokContextUsage{}, false
	}
	db, err := openSQLiteRO(dbPath, 300)
	if err != nil {
		return GrokContextUsage{}, false
	}
	defer db.Close()

	var manifestRaw string
	var rootHex string
	if err := db.QueryRow(`SELECT value FROM ItemTable WHERE key='agentHost:sessionManifest'`).Scan(&manifestRaw); err == nil && manifestRaw != "" {
		var m struct {
			LatestRootBlobIDHex string `json:"latestRootBlobIdHex"`
		}
		if json.Unmarshal([]byte(manifestRaw), &m) == nil {
			rootHex = strings.TrimSpace(m.LatestRootBlobIDHex)
		}
	}
	if rootHex == "" {
		if raw, err := os.ReadFile(filepath.Join(filepath.Dir(dbPath), "meta.json")); err == nil {
			var m struct {
				LatestRootBlobIDHex string `json:"latestRootBlobIdHex"`
			}
			if json.Unmarshal(raw, &m) == nil {
				rootHex = strings.TrimSpace(m.LatestRootBlobIDHex)
			}
		}
	}
	if rootHex == "" {
		return GrokContextUsage{}, false
	}

	var blob []byte
	if err := db.QueryRow(`SELECT value FROM cursorDiskKV WHERE key=?`, "agentKv:blob:"+rootHex).Scan(&blob); err != nil || len(blob) == 0 {
		return GrokContextUsage{}, false
	}
	return parseGrokRootContextBlob(blob)
}

// parseGrokRootContextBlob 解析 Grok agent-host 根快照 protobuf 中 field 5 承载的实时上下文构成。
func parseGrokRootContextBlob(blob []byte) (GrokContextUsage, bool) {
	var out GrokContextUsage
	found := false
	walkProtoFields(blob, func(fnum uint64, wt byte, varint uint64, payload []byte) bool {
		if fnum != 5 || wt != 2 {
			return true
		}
		var used, window int
		var cats []GrokContextCategory
		walkProtoFields(payload, func(fn uint64, w byte, v uint64, sub []byte) bool {
			switch {
			case fn == 1 && w == 0:
				used = int(v)
			case fn == 2 && w == 0:
				window = int(v)
			case fn == 3 && w == 2:
				walkProtoFields(sub, func(bn uint64, bw byte, bv uint64, bsub []byte) bool {
					switch {
					case bn == 1 && bw == 0 && used == 0:
						used = int(bv)
					case bn == 2 && bw == 0 && window == 0:
						window = int(bv)
					case bn == 3 && bw == 2:
						var cat GrokContextCategory
						walkProtoFields(bsub, func(cn uint64, cw byte, cv uint64, csub []byte) bool {
							switch {
							case cn == 1 && cw == 2:
								cat.ID = strings.TrimSpace(string(csub))
							case cn == 2 && cw == 2:
								cat.Name = strings.TrimSpace(string(csub))
							case cn == 3 && cw == 0:
								cat.Tokens = int(cv)
							case cn == 4 && cw == 0:
								cat.Chars = int(cv)
							}
							return true
						})
						if cat.ID != "" || cat.Name != "" {
							cats = append(cats, cat)
						}
					}
					return true
				})
			}
			return true
		})
		if used > 0 && window > 0 {
			out = GrokContextUsage{
				Context:    Context{Used: used, Window: window},
				Categories: cats,
			}
			found = true
			return false
		}
		return true
	})
	return out, found
}

// walkProtoFields 以严格越界防护遍历标准 protobuf wire 格式字段，避免引入额外依赖。
func walkProtoFields(data []byte, visit func(fnum uint64, wt byte, varint uint64, payload []byte) bool) {
	i := 0
	for i < len(data) {
		tag, n := readProtoVarint(data[i:])
		if n <= 0 {
			return
		}
		i += n
		fnum := tag >> 3
		wt := byte(tag & 7)
		if fnum == 0 {
			return
		}
		switch wt {
		case 0:
			v, m := readProtoVarint(data[i:])
			if m <= 0 {
				return
			}
			i += m
			if !visit(fnum, wt, v, nil) {
				return
			}
		case 1:
			if i+8 > len(data) {
				return
			}
			p := data[i : i+8]
			i += 8
			if !visit(fnum, wt, 0, p) {
				return
			}
		case 2:
			ln, m := readProtoVarint(data[i:])
			if m <= 0 {
				return
			}
			i += m
			if ln > uint64(len(data)-i) {
				return
			}
			p := data[i : i+int(ln)]
			i += int(ln)
			if !visit(fnum, wt, 0, p) {
				return
			}
		case 5:
			if i+4 > len(data) {
				return
			}
			p := data[i : i+4]
			i += 4
			if !visit(fnum, wt, 0, p) {
				return
			}
		default:
			return
		}
	}
}

func readProtoVarint(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		c := b[i]
		if i == 9 && c > 1 {
			return 0, 0
		}
		v |= uint64(c&0x7f) << (7 * i)
		if c&0x80 == 0 {
			return v, i + 1
		}
	}
	return 0, 0
}
