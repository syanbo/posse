package sandbox

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ProfileSeatbelt 按 Spec 生成完全参数化的 macOS Seatbelt（SBPL）策略与对应的 -D 参数列表。
// 所有路径均通过 (param "KEY") + -D KEY=VALUE 传递，禁止拼接进策略源码以杜绝 SBPL 注入。
func ProfileSeatbelt(s Spec) (string, []string, error) {
	mode := s.Mode
	if mode == "" {
		mode = ModeReadOnly
	}
	if mode != ModeReadOnly && mode != ModeWorkspace {
		return "", nil, fmt.Errorf("unsupported sandbox mode %q", mode)
	}
	denyWrite, err := resolveUniquePaths(s.DenyWrite)
	if err != nil {
		return "", nil, fmt.Errorf("resolve deny write paths: %w", err)
	}
	net := s.Net
	if net == "" {
		net = NetNone
	}
	switch net {
	case NetNone:
	case NetEgress:
		if s.EgressPort < 1 || s.EgressPort > 65535 {
			return "", nil, fmt.Errorf("egress network mode requires valid EgressPort (1..65535), got %d", s.EgressPort)
		}
	default:
		return "", nil, fmt.Errorf("unsupported sandbox network mode %q", net)
	}
	home, err := ResolveRealPath(s.Home)
	if err != nil {
		return "", nil, fmt.Errorf("resolve home: %w", err)
	}
	writeRoots, err := resolveUniquePaths(s.WriteRoots)
	if err != nil {
		return "", nil, fmt.Errorf("resolve write roots: %w", err)
	}
	if len(writeRoots) == 0 {
		return "", nil, errors.New("at least one write scratch root is required")
	}
	readRoots, err := resolveUniquePaths(append(slices.Clone(s.ReadRoots), writeRoots...))
	if err != nil {
		return "", nil, fmt.Errorf("resolve read roots: %w", err)
	}
	denyRead, err := resolveUniquePaths(s.DenyRead)
	if err != nil {
		return "", nil, fmt.Errorf("resolve deny read paths: %w", err)
	}

	var ancestors []string
	ancSeen := map[string]bool{}
	for _, r := range readRoots {
		for _, a := range AncestorDirs(home, r) {
			if !ancSeen[a] {
				ancSeen[a] = true
				ancestors = append(ancestors, a)
			}
		}
	}

	var params []string
	addParam := func(k, v string) {
		params = append(params, "-D", k+"="+v)
	}
	addParam("HOME", home)

	var b strings.Builder
	b.WriteString("(version 1)\n")
	b.WriteString("(allow default)\n")

	// 1. 写保护：全盘禁写，仅放行私有 scratch（及可选受控任务报告目录）与 /dev/null、/dev/zero
	b.WriteString("(deny file-write*)\n")
	b.WriteString("(allow file-write*\n")
	for i, w := range writeRoots {
		k := fmt.Sprintf("WRITE%d", i)
		addParam(k, w)
		fmt.Fprintf(&b, "  (subpath (param %q))\n", k)
	}
	b.WriteString("  (literal \"/dev/null\")\n")
	b.WriteString("  (literal \"/dev/zero\"))\n")
	if mode == ModeWorkspace || len(denyWrite) > 0 {
		// SBPL 后写规则优先生效：工作区模式下仍严禁写 .git/hooks、.git/config 以及显式保护的引擎配置/hooks/skills 目录。
		b.WriteString("(deny file-write*\n")
		for i, dw := range denyWrite {
			k := fmt.Sprintf("DENYW%d", i)
			addParam(k, dw)
			fmt.Fprintf(&b, "  (subpath (param %q))\n", k)
		}
		writeGitProtectionSBPL(&b)
		b.WriteString(")\n")
	}

	// 2. 读保护：HOME 默认全拒，仅放行工作区/scratch/受控笔记及其祖先目录 metadata
	b.WriteString("(deny file-read* (subpath (param \"HOME\")))\n")
	if len(ancestors) > 0 {
		b.WriteString("(allow file-read-metadata\n")
		for i, a := range ancestors {
			k := fmt.Sprintf("ANC%d", i)
			addParam(k, a)
			fmt.Fprintf(&b, "  (literal (param %q))\n", k)
		}
		b.WriteString(")\n")
	}
	if len(readRoots) > 0 {
		b.WriteString("(allow file-read*\n")
		for i, r := range readRoots {
			k := fmt.Sprintf("READ%d", i)
			addParam(k, r)
			fmt.Fprintf(&b, "  (subpath (param %q))\n", k)
		}
		b.WriteString(")\n")
	}

	// 3. 读白名单内部二次覆盖拒绝（SBPL 后写规则优先生效，阻断敏感子路径与工作区内 .env 文件）
	b.WriteString("(deny file-read*\n")
	for i, d := range denyRead {
		k := fmt.Sprintf("DENY%d", i)
		addParam(k, d)
		fmt.Fprintf(&b, "  (subpath (param %q))\n", k)
	}
	b.WriteString("  (regex #\"/\\.env(\\.[^/]*)?$\"))\n")

	// 4. 网络与 IPC 隔离：全断 TCP/UDP/DNS/Unix socket；NetEgress 仅额外放行本次调用专属回环端口。
	b.WriteString("(deny network*)\n")
	if net == NetEgress {
		fmt.Fprintf(&b, "(allow network-outbound (remote ip \"localhost:%d\"))\n", s.EgressPort)
	}
	b.WriteString("(deny mach-lookup)\n")
	b.WriteString("(allow mach-lookup\n")
	b.WriteString("  (global-name \"com.apple.trustd.agent\")\n")
	b.WriteString("  (global-name \"com.apple.system.opendirectoryd.libinfo\")\n")
	b.WriteString("  (global-name \"com.apple.system.notification_center\")\n")
	b.WriteString("  (global-name \"com.apple.logd\")\n")
	if net == NetEgress {
		// macOS /usr/bin/curl 走 Security/SystemConfiguration 校验证书链与代理配置所需最小只读服务
		b.WriteString("  (global-name \"com.apple.SystemConfiguration.configd\")\n")
	}
	b.WriteString(")\n")
	b.WriteString("(deny appleevent-send)\n")
	b.WriteString("(deny lsopen)\n")

	return b.String(), params, nil
}

// writeGitProtectionSBPL 追加共享的 Git 写保护正则到已打开的 (deny file-write* ...) 块内。
// 除 hooks 与 config* 外，还保护 .git 本身（目录或 worktree .git 文件）、commondir/gitdir 重定向文件，
// 以及 .git/worktrees 与 .git/modules 入口，防止通过 rename(2) 移走目录再改写 hooks/config，
// 或改写 .git / commondir / gitdir 指针将 Git 元数据重定向到沙箱内可控目录。
func writeGitProtectionSBPL(b *strings.Builder) {
	b.WriteString("  (regex #\"/\\.git$\")\n")
	b.WriteString("  (regex #\"/\\.git/hooks(/|$)\")\n")
	b.WriteString("  (regex #\"/\\.git/config(\\.[^/]*)?$\")\n")
	b.WriteString("  (regex #\"/\\.git/(commondir|gitdir)(\\.[^/]*)?$\")\n")
	b.WriteString("  (regex #\"/\\.git/worktrees$\")\n")
	b.WriteString("  (regex #\"/\\.git/worktrees/[^/]+$\")\n")
	b.WriteString("  (regex #\"/\\.git/worktrees/[^/]+/hooks(/|$)\")\n")
	b.WriteString("  (regex #\"/\\.git/worktrees/[^/]+/config(\\.[^/]*)?$\")\n")
	b.WriteString("  (regex #\"/\\.git/worktrees/[^/]+/(commondir|gitdir)(\\.[^/]*)?$\")\n")
	b.WriteString("  (regex #\"/\\.git/modules(/|$)\")\n")
}

func resolveUniquePaths(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, p := range raw {
		if strings.TrimSpace(p) == "" {
			continue
		}
		rp, err := ResolveRealPath(p)
		if err != nil {
			return nil, err
		}
		if !seen[rp] {
			seen[rp] = true
			out = append(out, rp)
		}
	}
	return out, nil
}
