package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	legacyPosseSkillMarker = "managed-by: posse"
	pluginSkillMarkerPref  = "managed-by: posse-plugin:"
)

// PluginSkillNames 提取插件清单中声明的内置 Skill 名称（去重、保持声明顺序）。
func PluginSkillNames(p Installed) []string {
	if len(p.Manifest.Contributes.Skills) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(p.Manifest.Contributes.Skills))
	out := make([]string, 0, len(p.Manifest.Contributes.Skills))
	for _, rel := range p.Manifest.Contributes.Skills {
		name := filepath.Base(filepath.Clean(rel))
		if name == "" || name == "." || name == string(filepath.Separator) {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

// SyncPluginSkills 在显式安装/启用单个插件时同步其随附的 skills/ 到用户全局技能目录：
// ~/.agents/skills/<name>/SKILL.md、~/.claude/skills/<name> 和 ~/.gemini/config/skills/<name>。
// 绝不在 daemon 启动扫描时调用全局清扫，避免 ~/.posse 与 ~/.posse-dev 互相删技能。
func SyncPluginSkills(userHome string, p Installed) error {
	if userHome == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return err
		}
	}
	marker := pluginSkillMarkerPref + p.Manifest.ID
	for _, rel := range p.Manifest.Contributes.Skills {
		srcDir, err := ResolveInside(p.Dir, rel)
		if err != nil {
			return err
		}
		srcFile := filepath.Join(srcDir, "SKILL.md")
		raw, err := os.ReadFile(srcFile)
		if err != nil {
			return fmt.Errorf("read plugin skill %s: %w", rel, err)
		}
		skillName := filepath.Base(srcDir)
		content := injectPluginSkillMarker(string(raw), marker)

		agentsDir := filepath.Join(userHome, ".agents", "skills", skillName)
		agentsFile := filepath.Join(agentsDir, "SKILL.md")
		if existing, err := os.ReadFile(agentsFile); err == nil {
			// 允许覆盖本插件已安装的技能；同时兼容接管旧版 posse.android 遗留的 managed-by: posse 标记。
			if !canOverwriteSkill(string(existing), marker, p.Manifest.ID, skillName) {
				return fmt.Errorf("skill %q already exists and is not managed by plugin %q", skillName, p.Manifest.ID)
			}
		}
		if err := os.MkdirAll(agentsDir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(agentsFile, []byte(content), 0o644); err != nil {
			return err
		}
		// 兼容迁移：若之前由 npx skills 写入过本地锁记录，迁移到插件托管后清理旧本地锁项避免 LockMissing。
		if p.Manifest.ID == OfficialAndroid && skillName == "posse-android" {
			_ = removeSkillLockEntry(userHome, skillName)
		}

		// 同步相对软链至 Claude（~/.claude/skills）与 Antigravity（~/.gemini/config/skills）
		if err := ensureRelativeSkillLink(filepath.Join(userHome, ".claude", "skills", skillName), agentsDir); err != nil {
			return err
		}
		if err := ensureRelativeSkillLink(filepath.Join(userHome, ".gemini", "config", "skills", skillName), agentsDir); err != nil {
			return err
		}
	}
	return nil
}

// RemovePluginSkills 在用户显式禁用或卸载单个插件时，仅移除由该插件标记托管的技能与软链。
func RemovePluginSkills(userHome string, p Installed) error {
	if userHome == "" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return err
		}
	}
	marker := pluginSkillMarkerPref + p.Manifest.ID
	for _, rel := range p.Manifest.Contributes.Skills {
		skillName := filepath.Base(filepath.Clean(rel))
		agentsDir := filepath.Join(userHome, ".agents", "skills", skillName)
		agentsFile := filepath.Join(agentsDir, "SKILL.md")
		existing, err := os.ReadFile(agentsFile)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		if !canOverwriteSkill(string(existing), marker, p.Manifest.ID, skillName) {
			continue
		}
		_ = removeSkillLinkIfTarget(filepath.Join(userHome, ".claude", "skills", skillName), agentsDir)
		_ = removeSkillLinkIfTarget(filepath.Join(userHome, ".gemini", "config", "skills", skillName), agentsDir)
		if err := os.RemoveAll(agentsDir); err != nil {
			return err
		}
		_ = removeSkillLockEntry(userHome, skillName)
	}
	return nil
}

func canOverwriteSkill(content, marker, pluginID, skillName string) bool {
	lines := skillFrontmatterLines(content)
	for _, l := range lines {
		if l == marker {
			return true
		}
		if IsOfficialID(pluginID) && strings.HasPrefix(skillName, "posse-") && l == legacyPosseSkillMarker {
			return true
		}
	}
	return false
}

func skillFrontmatterLines(src string) []string {
	rest, ok := strings.CutPrefix(src, "---\n")
	if !ok {
		return nil
	}
	head, _, ok := strings.Cut(rest, "\n---")
	if !ok {
		return nil
	}
	rawLines := strings.Split(head, "\n")
	out := make([]string, 0, len(rawLines))
	for _, l := range rawLines {
		out = append(out, strings.TrimSpace(l))
	}
	return out
}

func injectPluginSkillMarker(src, marker string) string {
	if strings.Contains(src, marker) {
		return src
	}
	rest, ok := strings.CutPrefix(src, "---\n")
	if !ok {
		return "---\nmetadata:\n  " + marker + "\n---\n\n" + src
	}
	head, tail, ok := strings.Cut(rest, "\n---")
	if !ok {
		return src
	}
	// 替换旧 managed-by 行（若有），否则追加到 metadata 下
	lines := strings.Split(head, "\n")
	replaced := false
	hasMeta := false
	for i, l := range lines {
		trim := strings.TrimSpace(l)
		if strings.HasPrefix(trim, "managed-by:") {
			lines[i] = "  " + marker
			replaced = true
		}
		if trim == "metadata:" {
			hasMeta = true
		}
	}
	if !replaced {
		if hasMeta {
			lines = append(lines, "  "+marker)
		} else {
			lines = append(lines, "metadata:", "  "+marker)
		}
	}
	return "---\n" + strings.Join(lines, "\n") + "\n---" + tail
}

func ensureRelativeSkillLink(linkPath, targetDir string) error {
	if fi, err := os.Lstat(linkPath); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			cur, _ := os.Readlink(linkPath)
			resolved := cur
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Clean(filepath.Join(filepath.Dir(linkPath), resolved))
			}
			if filepath.Clean(resolved) == filepath.Clean(targetDir) {
				return nil
			}
		}
		// 用户已有同名自定义技能或指向别处的链接，不覆盖
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		return err
	}
	rel, err := filepath.Rel(filepath.Dir(linkPath), targetDir)
	if err != nil {
		return err
	}
	return os.Symlink(rel, linkPath)
}

func removeSkillLinkIfTarget(linkPath, targetDir string) error {
	fi, err := os.Lstat(linkPath)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	cur, err := os.Readlink(linkPath)
	if err != nil {
		return nil
	}
	resolved := cur
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Clean(filepath.Join(filepath.Dir(linkPath), resolved))
	}
	if filepath.Clean(resolved) == filepath.Clean(targetDir) {
		return os.Remove(linkPath)
	}
	return nil
}

// removeSkillLockEntry 清理 ~/.agents/.skill-lock.json 中的对应条目，防止删除技能后触发 LockMissing 体检告警。
func removeSkillLockEntry(userHome, skillName string) error {
	lockPath := filepath.Join(userHome, ".agents", ".skill-lock.json")
	raw, err := os.ReadFile(lockPath)
	if err != nil {
		return nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	skillsObj, ok := doc["skills"].(map[string]any)
	if !ok {
		return nil
	}
	if _, exists := skillsObj[skillName]; !exists {
		return nil
	}
	delete(skillsObj, skillName)
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	tmp := lockPath + ".tmp"
	if err := os.WriteFile(tmp, out, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, lockPath)
}
