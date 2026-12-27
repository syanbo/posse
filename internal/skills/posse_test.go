package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestPosseSkillFiles(t *testing.T) {
	for _, s := range PosseSkills() {
		m := parseMeta(s.Content)
		if m.Name != s.Name || m.Description == "" || !m.Posse {
			t.Errorf("%s: %+v", s.Name, m)
		}
		if !strings.HasPrefix(s.Name, "posse-") {
			t.Errorf("%s: no posse prefix", s.Name)
		}
	}
	// description 里有 ": "，要加引号才是合法 YAML，Cursor 才认这个技能
	line := strings.SplitN(strings.TrimPrefix(TasksFrontmatter(), "---\nname: posse-tasks\ndescription: "), "\n", 2)[0]
	var desc string
	if err := json.Unmarshal([]byte(line), &desc); err != nil || desc != TasksDescription {
		t.Fatalf("description not a quoted string: %q %v", line, err)
	}
	if m := parseMeta(PosseSkills()[1].Content); !m.ModelOff {
		t.Error("posse-rename should be invoked by the user only")
	}
	if m := parseMeta(PosseSkills()[2].Content); !m.ModelOff {
		t.Error("posse-learn should be invoked by the user only")
	}
}

func TestReadPosse(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	st := ReadPosse(home)
	if st.Installed() || len(st.Missing) != len(PosseSkills()) || st.Current() {
		t.Fatalf("empty home: %+v", st)
	}
	if err := CopyPosse(home, PosseNames(), true); err != nil {
		t.Fatal(err)
	}
	st = ReadPosse(home)
	if !st.Current() || !st.Installed() || !st.Claude || st.NPX {
		t.Fatalf("copied: %+v", st)
	}
	// Claude 那边是相对链接，扫描认得出是 Posse 的、同一份
	cat := Scan(Options{Home: home})
	for _, n := range PosseNames() {
		sk := find(t, cat, n, ScopeUser)
		if !sk.Meta.Posse || sk.Agents[Claude].State == Unseen || sk.Agents[Codex].State == Unseen {
			t.Errorf("%s: %+v", n, sk)
		}
	}
	if len(cat.Issues) != 0 {
		t.Errorf("issues: %+v", cat.Issues)
	}
	// 旧版的内容算要更新；再复制一次就是这一版
	file := filepath.Join(home, ".agents", "skills", TasksSkill, "SKILL.md")
	os.WriteFile(file, []byte(withMarker(TasksFrontmatter())+"old body\n"), 0o644)
	if st := ReadPosse(home); !slices.Equal(st.Outdated, []string{TasksSkill}) || !slices.Equal(st.Pending(), []string{TasksSkill}) {
		t.Fatalf("outdated: %+v", st)
	}
	if err := CopyPosse(home, []string{TasksSkill}, true); err != nil {
		t.Fatal(err)
	}
	if st := ReadPosse(home); !st.Current() {
		t.Fatalf("after update: %+v", st)
	}
	// 锁文件里记着 Posse 的来源：是 npx 装的
	src, _ := PosseSourceDir()
	lock, _ := json.Marshal(map[string]any{"version": 3, "skills": map[string]any{TasksSkill: map[string]string{"source": src, "sourceType": "local"}}})
	write(t, filepath.Join(home, ".agents", ".skill-lock.json"), string(lock))
	if st := ReadPosse(home); !st.NPX {
		t.Fatalf("npx: %+v", st)
	}
}

// 用户自己有同名技能：不算装了，也不覆盖
func TestPosseTaken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	skill(t, filepath.Join(home, ".agents", "skills", TasksSkill), TasksSkill, "")
	skill(t, filepath.Join(home, ".claude", "skills", RenameSkill), RenameSkill, "")
	skill(t, filepath.Join(home, ".agents", "skills", LearnSkill), LearnSkill, "")
	skill(t, filepath.Join(home, ".agents", "skills", CLISkill), CLISkill, "")
	st := ReadPosse(home)
	if !slices.Equal(st.Taken, []string{TasksSkill, RenameSkill, LearnSkill, CLISkill}) || st.Installed() || len(st.Pending()) != 0 {
		t.Fatalf("taken: %+v", st)
	}
	if err := CopyPosse(home, []string{TasksSkill}, false); err == nil {
		t.Fatal("overwrote the user's skill")
	}
	if err := CopyPosse(home, []string{RenameSkill}, true); err == nil {
		t.Fatal("replaced the user's Claude skill with a link")
	}
}

func TestWritePosseSource(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir, err := PosseSourceDir()
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "session-namer", "SKILL.md"), "old")
	if got, err := WritePosseSource(); err != nil || got != dir {
		t.Fatal(got, err)
	}
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := slices.Sorted(slices.Values(PosseNames())); !slices.Equal(names, want) {
		t.Fatalf("source: %v", names)
	}
	args := PosseInstall(dir, PosseNames(), true).Args()
	want := []string{dir, "-g", "-a", "codex", "-a", "claude-code", "-s", TasksSkill, "-s", RenameSkill, "-s", LearnSkill, "-s", CLISkill, "-y"}
	if !slices.Equal(args[len(args)-len(want):], want) {
		t.Fatalf("install args %q", args)
	}
}

func TestPosseInstallLine(t *testing.T) {
	for _, mode := range []string{"install", "existing directory", "broken link", "installer failed", "link failed"} {
		t.Run(mode, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), "home ' $(false)")
			source := filepath.Join(t.TempDir(), "source ' $(false)")
			bin := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			for _, s := range PosseSkills() {
				write(t, filepath.Join(source, s.Name, "SKILL.md"), s.Content)
			}
			script := "#!/bin/sh\nmkdir -p \"$HOME/.agents/skills\" && cp -R \"$4/.\" \"$HOME/.agents/skills/\"\n"
			if mode == "installer failed" {
				script = "#!/bin/sh\nexit 7\n"
			}
			if err := os.WriteFile(filepath.Join(bin, "npx"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(home, ".gemini", "config", "skills")
			at := filepath.Join(dir, TasksSkill)
			switch mode {
			case "existing directory":
				write(t, filepath.Join(at, "SKILL.md"), "user skill")
			case "broken link":
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("missing", at); err != nil {
					t.Fatal(err)
				}
			case "link failed":
				write(t, dir, "user file")
			}
			out, err := exec.Command("/bin/sh", "-c", PosseInstallLine(source, home, PosseNames(), false)).CombinedOutput()
			if wantErr := strings.HasSuffix(mode, "failed"); (err != nil) != wantErr {
				t.Fatalf("install: %v\n%s", err, out)
			}
			if mode == "link failed" {
				return
			}
			for _, name := range PosseNames() {
				path := filepath.Join(dir, name)
				if mode == "installer failed" {
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Fatalf("link after failed install: %v", err)
					}
					continue
				}
				if name == TasksSkill && mode == "existing directory" {
					if b, err := os.ReadFile(filepath.Join(path, "SKILL.md")); err != nil || string(b) != "user skill" {
						t.Fatalf("user skill changed: %q, %v", b, err)
					}
					continue
				}
				want := filepath.Join("..", "..", "..", ".agents", "skills", name)
				if name == TasksSkill && mode == "broken link" {
					want = "missing"
				}
				if got, err := os.Readlink(path); err != nil || got != want {
					t.Fatalf("link %s = %q, %v; want %q", name, got, err, want)
				}
			}
		})
	}
}

// posse task guide --skill 给用户自己放的技能不带标记，Posse 不去更新、删除它
func TestTasksFrontmatterUnmarked(t *testing.T) {
	if parseMeta(TasksFrontmatter() + "body").Posse {
		t.Fatal("--skill output carries the Posse marker")
	}
	if !strings.HasPrefix(PosseSkills()[0].Content, strings.TrimSuffix(TasksFrontmatter(), "---\n\n")) {
		t.Fatal("installed posse-tasks no longer starts with the same frontmatter")
	}
}

// Claude 的目录里同名的是用户自己的：整批不建 Claude 链接
func TestLinkClaude(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if !ReadPosse(home).LinkClaude() {
		t.Fatal("first install should link Claude")
	}
	if err := CopyPosse(home, []string{TasksSkill}, true); err != nil {
		t.Fatal(err)
	}
	if err := CopyPosse(home, []string{RenameSkill}, false); err != nil {
		t.Fatal(err)
	}
	skill(t, filepath.Join(home, ".claude", "skills", RenameSkill), RenameSkill, "")
	os.WriteFile(filepath.Join(home, ".agents", "skills", RenameSkill, "SKILL.md"), []byte(PosseSkills()[1].Content+"old\n"), 0o644)
	st := ReadPosse(home)
	if !st.Claude || !slices.Equal(st.ClaudeTaken, []string{RenameSkill}) || st.LinkClaude() {
		t.Fatalf("claude taken: %+v link=%v", st, st.LinkClaude())
	}
}

// posseDigest 是自带技能内容的摘要，测试拿它核对改了内容有没有加版本。
func posseDigest() string {
	h := sha256.New()
	for _, s := range PosseSkills() {
		h.Write([]byte(s.Name + "\x00" + s.Content + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// 改了技能内容要给 posseSkillsVersion 加一，再把这里换成新的摘要：
// 不加版本，装着旧内容的旧 Posse 和新 Posse 会轮流把对方装的换掉。
func TestPosseSkillsVersion(t *testing.T) {
	const version, digest = 10, "aaf5c1552492"
	if posseSkillsVersion != version || posseDigest() != digest {
		t.Fatalf("skills content is %s at version %d: bump posseSkillsVersion and update this test", posseDigest(), posseSkillsVersion)
	}
	for _, s := range PosseSkills() {
		if fileVersion(s.Content) != posseSkillsVersion {
			t.Errorf("%s: version %d", s.Name, fileVersion(s.Content))
		}
	}
}

// 装上的比这一版新（更新的 Posse 装的）：不算要更新，不降级；比这一版旧的照常更新
func TestPosseNewerInstalled(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := CopyPosse(home, PosseNames(), true); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, ".agents", "skills", TasksSkill, "SKILL.md")
	curVer := versionKey + `: "` + strconv.Itoa(posseSkillsVersion) + `"`
	nextVer := versionKey + `: "` + strconv.Itoa(posseSkillsVersion+1) + `"`
	newer := strings.Replace(PosseSkills()[0].Content, curVer, nextVer, 1) + "newer body\n"
	os.WriteFile(file, []byte(newer), 0o644)
	if st := ReadPosse(home); !st.Current() {
		t.Fatalf("newer install treated as outdated: %+v", st)
	}
	older := strings.Replace(PosseSkills()[0].Content, "  "+curVer+"\n", "", 1) + "older body\n"
	os.WriteFile(file, []byte(older), 0o644)
	if st := ReadPosse(home); !slices.Equal(st.Outdated, []string{TasksSkill}) {
		t.Fatalf("older install: %+v", st)
	}
}

func TestSyncRemovePosseSkillAndTargets(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	// 1. 单独同步 posse-rename 到主目录 + Claude + Antigravity
	if err := SyncPosseSkill(home, RenameSkill, true, true); err != nil {
		t.Fatalf("SyncPosseSkill: %v", err)
	}
	if !HasSkillForAgent(home, RenameSkill, "claude") || !HasSkillForAgent(home, RenameSkill, "antigravity") || !HasSkillForAgent(home, RenameSkill, "codex") {
		t.Fatalf("expected HasSkillForAgent true across agents after sync")
	}
	st := ReadPosse(home)
	if !st.Claude || !st.Antigravity {
		t.Fatalf("expected Claude and Antigravity linked: %+v", st)
	}
	if pend := st.PendingExcluding([]string{TasksSkill, LearnSkill, CLISkill}); len(pend) != 0 {
		t.Fatalf("PendingExcluding should skip disabled skills, got %v", pend)
	}

	// 2. 关闭 Claude 软链目标：仅移除软链，不删主目录
	if err := SetPosseSyncTarget(home, PosseSyncTargetClaude, false); err != nil {
		t.Fatalf("SetPosseSyncTarget claude off: %v", err)
	}
	if HasSkillForAgent(home, RenameSkill, "claude") {
		t.Fatalf("expected claude symlink removed")
	}
	if !HasSkillForAgent(home, RenameSkill, "codex") {
		t.Fatalf("expected primary ~/.agents/skills preserved")
	}

	// 3. 安全移除 Posse 托管的 posse-rename
	if err := RemovePosseSkill(home, RenameSkill); err != nil {
		t.Fatalf("RemovePosseSkill: %v", err)
	}
	if HasSkillForAgent(home, RenameSkill, "codex") || HasSkillForAgent(home, RenameSkill, "antigravity") {
		t.Fatalf("expected posse-rename removed from primary and antigravity")
	}

	// 4. 用户自建同名技能不允许被 RemovePosseSkill 删除，且 ParseMeta 正确识别插件标记
	userDir := filepath.Join(home, ".agents", "skills", RenameSkill)
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "SKILL.md"), []byte("---\nname: posse-rename\ndescription: custom\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RemovePosseSkill(home, RenameSkill); err == nil {
		t.Fatalf("expected RemovePosseSkill to refuse user-managed skill")
	}

	m := ParseMeta("---\nname: posse-android\nmetadata:\n  managed-by: posse-plugin:posse.android\n---\n")
	if m.Posse || m.PluginID != "posse.android" {
		t.Fatalf("ParseMeta plugin marker = %+v, want PluginID=posse.android Posse=false", m)
	}

	lineNoAgy := PosseInstallLineForTargets("/tmp/src", home, []string{RenameSkill}, true, false)
	if strings.Contains(lineNoAgy, ".gemini/config/skills") {
		t.Fatalf("PosseInstallLineForTargets(antigravity=false) should omit antigravity symlink: %s", lineNoAgy)
	}
	lineWithAgy := PosseInstallLineForTargets("/tmp/src", home, []string{RenameSkill}, true, true)
	if !strings.Contains(lineWithAgy, ".gemini/config/skills") {
		t.Fatalf("PosseInstallLineForTargets(antigravity=true) should include antigravity symlink: %s", lineWithAgy)
	}
}
