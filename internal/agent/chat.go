package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// 聊天磁贴与托管 worktree 目录：统一默认落在 ~/Posse/{drafts,worktrees}（开发版 worktrees-dev），
// 与存放凭据和数据库的 ~/.posse / ~/.posse-dev 物理隔离，且草稿与 worktree 互不为父子目录。
// 自定义路径存在 agents.json，窗口改、常驻进程每次启动 agent 或创建 worktree 时读。

// ChatDir 是草稿目录：设置里改过的，否则是 ~/Posse/drafts。
func ChatDir(home string) string {
	if d := strings.TrimSpace(loadSettings(home).ChatDir); d != "" {
		return filepath.Clean(d)
	}
	return DefaultChatDir()
}

// HasCustomChatDir 报告用户是否在 agents.json 中显式自定义了草稿目录。
func HasCustomChatDir(home string) bool {
	return strings.TrimSpace(loadSettings(home).ChatDir) != ""
}

// DefaultChatDir 是 ~/Posse/drafts：与 ~/Posse/worktrees 同级隔离，访达和聚焦可直接访问，且不触发点目录拦截。
func DefaultChatDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Posse", "drafts")
}

// LegacyDefaultChatDir 是历史默认草稿目录 ~/Posse，仅用于兼容尚未迁移的旧工作区。
func LegacyDefaultChatDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Posse")
}

// DefaultWorktreeDir 返回指定 Posse home 对应的默认托管 worktree 根目录：
// 日常 ~/.posse → ~/Posse/worktrees；开发 ~/.posse-dev → ~/Posse/worktrees-dev；
// 其他显式指定的自定义 POSSE_HOME（如隔离测试或服务端目录）→ $POSSE_HOME/worktrees。
func DefaultWorktreeDir(home string) string {
	userHome, err := os.UserHomeDir()
	if err == nil && userHome != "" && strings.TrimSpace(home) != "" {
		cfgClean := filepath.Clean(home)
		if cfgClean == filepath.Clean(filepath.Join(userHome, ".posse")) {
			return filepath.Join(userHome, "Posse", "worktrees")
		}
		if cfgClean == filepath.Clean(filepath.Join(userHome, ".posse-dev")) {
			return filepath.Join(userHome, "Posse", "worktrees-dev")
		}
	}
	return filepath.Join(home, "worktrees")
}

// HasCustomWorktreeDir 报告用户是否在 agents.json 中显式自定义了 worktree 根目录。
func HasCustomWorktreeDir(home string) bool {
	return strings.TrimSpace(loadSettings(home).WorktreeDir) != ""
}

// WorktreeDir 返回当前生效的托管 worktree 根目录；配置缺失或非法时回退默认目录。
func WorktreeDir(home string) string {
	if d := strings.TrimSpace(loadSettings(home).WorktreeDir); d != "" {
		clean := filepath.Clean(d)
		if validateManagedDir(clean, ChatDir(home)) == nil {
			return clean
		}
	}
	return DefaultWorktreeDir(home)
}

// SetChatDir 改草稿目录，dir 为空或等于默认目录时恢复默认；拒绝根目录、home、~/.posse* 以及与 worktree 目录重叠。
func SetChatDir(home, dir string) error {
	clean := strings.TrimSpace(dir)
	target := DefaultChatDir()
	if clean != "" {
		target = filepath.Clean(clean)
	}
	if err := validateManagedDir(target, WorktreeDir(home)); err != nil {
		return err
	}
	s := loadSettings(home)
	s.ChatDir = target
	if clean == "" || sameResolvedPath(target, DefaultChatDir()) {
		s.ChatDir = ""
	}
	return saveSettings(home, s)
}

// SetWorktreeDir 改托管 worktree 根目录，dir 为空或等于默认目录时恢复默认；拒绝根目录、home、~/.posse* 以及与草稿目录重叠。
func SetWorktreeDir(home, dir string) error {
	clean := strings.TrimSpace(dir)
	def := DefaultWorktreeDir(home)
	target := def
	if clean != "" {
		target = filepath.Clean(clean)
	}
	if err := validateManagedDir(target, ChatDir(home)); err != nil {
		return err
	}
	s := loadSettings(home)
	s.WorktreeDir = target
	if clean == "" || sameResolvedPath(target, def) {
		s.WorktreeDir = ""
	}
	return saveSettings(home, s)
}

func validateManagedDir(target, other string) error {
	if target == "" || !filepath.IsAbs(target) {
		return errors.New("managed folder path must be absolute")
	}
	resolved := resolvePathWithAncestors(target)
	userHome, _ := os.UserHomeDir()
	resolvedHome := ""
	if userHome != "" {
		resolvedHome = resolvePathWithAncestors(userHome)
	}
	if resolved == "/" || (resolvedHome != "" && resolved == resolvedHome) {
		return errors.New("managed folder cannot be root or home directory")
	}
	if resolvedHome != "" {
		for _, dot := range []string{".posse", ".posse-dev"} {
			protected := resolvePathWithAncestors(filepath.Join(resolvedHome, dot))
			if pathWithinOrEqual(resolved, protected) {
				return errors.New("managed folder cannot be inside ~/.posse or ~/.posse-dev")
			}
		}
	}
	if strings.TrimSpace(other) != "" {
		resolvedOther := resolvePathWithAncestors(other)
		if pathWithinOrEqual(resolved, resolvedOther) || pathWithinOrEqual(resolvedOther, resolved) {
			return errors.New("drafts folder and worktrees folder cannot overlap")
		}
	}
	return nil
}

func resolvePathWithAncestors(p string) string {
	clean := filepath.Clean(p)
	if real, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(real)
	}
	cur := clean
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, 1+len(tail))
			parts = append(parts, real)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
	}
}

func sameResolvedPath(a, b string) bool {
	return resolvePathWithAncestors(a) == resolvePathWithAncestors(b)
}

func pathWithinOrEqual(p, base string) bool {
	if p == "" || base == "" {
		return false
	}
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".." && !filepath.IsAbs(rel))
}

// chatFolderRe 是 NewChatFolder 起的名字；退出时只清理这种名字的空文件夹，不碰用户自己建的。
var chatFolderRe = regexp.MustCompile(`^\d{4}-\d{4}(-\d+)?$`)

// IsChatFolderName 判断目录名是不是 NewChatFolder 起的。
func IsChatFolderName(name string) bool { return chatFolderRe.MatchString(name) }

// IsChatFolder 判断 dir 是不是 chatDir 下面一次聊天的文件夹。
func IsChatFolder(chatDir, dir string) bool {
	return filepath.Dir(filepath.Clean(dir)) == filepath.Clean(chatDir) && IsChatFolderName(filepath.Base(dir))
}

// NewChatFolder 在 chatDir 下建一个按「月日-时分」命名的文件夹，同一分钟已有就加序号。
// 名字建好就不改：会话标题出来以后再改名，正在运行的 agent 的工作目录就失效了，Claude 按路径存的会话也接不上。
func NewChatFolder(chatDir string, now time.Time) (string, error) {
	if err := os.MkdirAll(chatDir, 0o755); err != nil {
		return "", err
	}
	base := now.Format("0102-1504")
	for i := 1; ; i++ {
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		dir := filepath.Join(chatDir, name)
		err := os.Mkdir(dir, 0o755)
		if err == nil {
			return dir, nil
		}
		if !os.IsExist(err) {
			return "", err
		}
	}
}
