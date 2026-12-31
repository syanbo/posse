package history

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func encodeTestVarint(v uint64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b |= 0x80
		}
		out = append(out, b)
		if v == 0 {
			return out
		}
	}
}

func encodeTestFieldVarint(fnum uint64, v uint64) []byte {
	out := encodeTestVarint((fnum << 3) | 0)
	return append(out, encodeTestVarint(v)...)
}

func encodeTestFieldBytes(fnum uint64, payload []byte) []byte {
	out := encodeTestVarint((fnum << 3) | 2)
	out = append(out, encodeTestVarint(uint64(len(payload)))...)
	return append(out, payload...)
}

func buildTestGrokRootBlob(used, window int, cats []GrokContextCategory) []byte {
	var bd []byte
	bd = append(bd, encodeTestFieldVarint(1, uint64(used))...)
	bd = append(bd, encodeTestFieldVarint(2, uint64(window))...)
	for _, c := range cats {
		var item []byte
		item = append(item, encodeTestFieldBytes(1, []byte(c.ID))...)
		item = append(item, encodeTestFieldBytes(2, []byte(c.Name))...)
		if c.Tokens > 0 {
			item = append(item, encodeTestFieldVarint(3, uint64(c.Tokens))...)
		}
		if c.Chars > 0 {
			item = append(item, encodeTestFieldVarint(4, uint64(c.Chars))...)
		}
		bd = append(bd, encodeTestFieldBytes(3, item)...)
	}
	var f5 []byte
	f5 = append(f5, encodeTestFieldVarint(1, uint64(used))...)
	f5 = append(f5, encodeTestFieldVarint(2, uint64(window))...)
	f5 = append(f5, encodeTestFieldBytes(3, bd)...)
	var root []byte
	root = append(root, encodeTestFieldBytes(1, make([]byte, 32))...)
	root = append(root, encodeTestFieldBytes(5, f5)...)
	root = append(root, encodeTestFieldBytes(9, []byte("file:///work/repo"))...)
	return root
}

func writeTestGrokSessionDB(t *testing.T, dbPath, sid, rootHex string, blob []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE ItemTable (key TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE cursorDiskKV (key TEXT PRIMARY KEY, value BLOB)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	manifest := `{"sessionId":"` + sid + `","latestRootBlobIdHex":"` + rootHex + `"}`
	if _, err := db.Exec(`INSERT INTO ItemTable (key, value) VALUES ('agentHost:sessionManifest', ?)`, manifest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO cursorDiskKV (key, value) VALUES (?, ?)`, "agentKv:blob:"+rootHex, blob); err != nil {
		t.Fatal(err)
	}
}

func TestReadGrokContextUsageAndReadContext(t *testing.T) {
	home := t.TempDir()
	sid := "17ee7d1f-ba06-4b4d-a5bc-cb0cad54892f"
	trDir := filepath.Join(home, ".grok", "agent-host", "projects", "repo", "agent-transcripts", sid)
	trPath := filepath.Join(trDir, sid+".jsonl")
	if err := os.MkdirAll(trDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cats := []GrokContextCategory{
		{ID: "system_prompt", Name: "System prompt", Tokens: 2072, Chars: 6900},
		{ID: "tools", Name: "Tool definitions", Tokens: 6697, Chars: 21500},
		{ID: "rules", Name: "Rules", Tokens: 6543, Chars: 20900},
		{ID: "skills", Name: "Skills", Tokens: 8843, Chars: 28000},
		{ID: "mcp", Name: "MCP & dynamic tools", Tokens: 3778, Chars: 12000},
		{ID: "subagents", Name: "Subagent definitions", Tokens: 2748, Chars: 8800},
		{ID: "summarized_conversation", Name: "Summarized conversation", Tokens: 0, Chars: 0},
		{ID: "conversation", Name: "Conversation", Tokens: 20549, Chars: 65000},
	}
	blob := buildTestGrokRootBlob(51230, 256000, cats)
	dbPath := filepath.Join(home, ".grok", "agent-host", "sessions", sid, "session.sqlite")
	writeTestGrokSessionDB(t, dbPath, sid, "deadbeef01", blob)

	u, ok := ReadGrokContextUsage(home, sid, trPath)
	if !ok {
		t.Fatal("expected ReadGrokContextUsage ok=true")
	}
	if u.Used != 51230 || u.Window != 256000 || u.Percent() != 20 {
		t.Fatalf("grok context = %+v", u.Context)
	}
	if len(u.Categories) != 8 {
		t.Fatalf("len(Categories) = %d, want 8: %+v", len(u.Categories), u.Categories)
	}
	sum := 0
	for _, c := range u.Categories {
		sum += c.Tokens
	}
	if sum != 51230 {
		t.Fatalf("category sum = %d, want 51230", sum)
	}

	// ReadContext("grok", trPath, "") 经 host-native 路径自动定位同会话 session.sqlite。
	c, ok := ReadContext("grok", trPath, "")
	if !ok || c.Used != 51230 || c.Window != 256000 || c.Percent() != 20 {
		t.Fatalf("ReadContext(grok) = %+v, ok=%v", c, ok)
	}

	// 畸形截断 protobuf 不得 panic，返回 ok=false。
	if _, ok := parseGrokRootContextBlob([]byte{0x2a, 0xff, 0xff, 0x01}); ok {
		t.Fatal("malformed blob should return ok=false")
	}

	// config.toml 默认 85%，显式配置后读取配置值。
	if got := GrokAutoCompactThresholdPercent(home); got != 85 {
		t.Fatalf("default threshold = %d, want 85", got)
	}
	cfgPath := filepath.Join(home, ".grok", "config.toml")
	if err := os.WriteFile(cfgPath, []byte("[ui]\ncompact_mode = false\n[session]\nauto_compact_threshold_percent = 80 # custom\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := GrokAutoCompactThresholdPercent(home); got != 80 {
		t.Fatalf("custom threshold = %d, want 80", got)
	}
}
