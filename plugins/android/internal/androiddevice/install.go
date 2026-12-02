package androiddevice

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type InstallResult struct {
	Package string
	Files   []string
	Err     error
	DataErr error
}

type selectedAPK struct {
	path     string
	before   os.FileInfo
	manifest apkIdentity
}

type installGroup struct {
	apk   []selectedAPK
	split map[string]bool
	cause error
}

// 先核对全部清单。一个 split 无法解析时，不能把同次选择的 base 当作完整的独立应用。
func (d Device) InstallPackages(ctx context.Context, files []string, report func(InstallResult)) error {
	paths, obbs, clean, err := d.expandAndroidPackages(ctx, files)
	if clean != nil {
		defer clean()
	}
	if err != nil {
		return err
	}
	var groups []installGroup
	indexes := map[string]int{}
	for _, file := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Stat(file)
		if err != nil {
			return err
		}
		if !filepath.IsAbs(file) || !info.Mode().IsRegular() || !strings.EqualFold(filepath.Ext(file), ".apk") {
			return errors.New("select a regular APK file")
		}
		m, err := readAPKIdentity(file)
		if err != nil {
			if report != nil {
				report(InstallResult{Files: []string{filepath.Base(file)}, Err: err})
			}
			return errors.New("correct the selected APK files before installation")
		}
		idx, ok := indexes[m.Package]
		if !ok {
			idx = len(groups)
			indexes[m.Package] = idx
			groups = append(groups, installGroup{split: map[string]bool{}})
		}
		g := &groups[idx]
		if len(g.apk) != 0 && g.apk[0].manifest.Version != m.Version {
			g.cause = errors.New("selected APKs for this app have different versions")
		}
		if g.split[m.Split] {
			g.cause = errors.New("multiple APKs were selected for the same base or split")
		}
		g.split[m.Split] = true
		g.apk = append(g.apk, selectedAPK{file, info, m})
	}
	if len(groups) == 0 {
		return errors.New("select one or more Android installation packages")
	}
	for pkg := range obbs {
		if _, ok := indexes[pkg]; !ok {
			return fmt.Errorf("no selected APK matches Android expansion data for %s", pkg)
		}
	}
	failed := false
	for _, g := range groups {
		if err := ctx.Err(); err != nil {
			return err
		}
		result := InstallResult{Package: g.apk[0].manifest.Package, Err: g.cause}
		for _, f := range g.apk {
			result.Files = append(result.Files, filepath.Base(f.path))
		}
		if result.Err == nil {
			result.Err = d.installAPKGroup(ctx, g.apk)
		}
		if result.Err == nil && len(obbs[result.Package]) != 0 {
			result.DataErr = d.installAndroidExpansions(ctx, result.Package, obbs[result.Package])
		}
		failed = failed || result.Err != nil || result.DataErr != nil
		if report != nil {
			report(result)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if failed {
		return errors.New("some Android packages or expansion data were not installed")
	}
	return nil
}

func (d Device) installAPKGroup(ctx context.Context, selected []selectedAPK) error {
	// Android 接收一组 split 时，把同版本的 base 放在最前，在单个包管理器会话中安装。
	base := slices.IndexFunc(selected, func(f selectedAPK) bool { return f.manifest.Split == "" })
	if base < 0 {
		return errors.New("select the base APK together with its splits")
	}
	cmd := "install"
	if len(selected) > 1 {
		cmd = "install-multiple"
	}
	args := []string{cmd, "-r", selected[base].path}
	for i, f := range selected {
		current, err := os.Stat(f.path)
		if err != nil {
			return err
		}
		if !os.SameFile(f.before, current) || current.Size() != f.before.Size() || !current.ModTime().Equal(f.before.ModTime()) {
			return errors.New("a selected APK changed before installation; select it again")
		}
		if i != base {
			args = append(args, f.path)
		}
	}
	out, err := d.run(ctx, args...)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "Success" {
			return nil
		}
	}
	return fmt.Errorf("Android installation failed: %s", strings.TrimSpace(out))
}
