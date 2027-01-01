package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"posse/internal/plugin"
	"posse/internal/rpc"
)

// stopRunningPluginBeforeMutate 在替换、升级、卸载或重载插件目录前，若常驻进程存活则先优雅停掉该插件，
// 防止旧进程存活时替换目录触发 macOS tccd 永久 EPERM。
func (e *env) stopRunningPluginBeforeMutate(id string) error {
	if !e.daemonUp() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return rpc.Call(ctx, e.socket, "plugin.stop", map[string]string{"id": id}, nil)
}

func (e *env) reloadDaemonPlugins(id string) {
	if !e.daemonUp() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = rpc.Call(ctx, e.socket, "plugin.reload", map[string]string{"id": id}, nil)
}

func cmdPluginInit(e *env, args []string) error {
	fs := flag.NewFlagSet("plugin init", flag.ContinueOnError)
	tmpl := fs.String("template", "cli", "template: theme, script, or cli")
	dir := fs.String("dir", "", "target directory (defaults to ./<id> or $POSSE_HOME/scripts for script)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "plugin init"); err != nil {
		return err
	}
	id := pos[0]
	target := *dir
	if target == "" {
		if *tmpl == "script" {
			target = plugin.ScriptsDir(e.home)
		} else {
			target = id
		}
	}
	if err := plugin.InitTemplate(target, id, *tmpl); err != nil {
		return err
	}
	return e.emit(map[string]string{"id": id, "template": *tmpl, "dir": target}, func() {
		fmt.Fprintf(e.out, "Created %s plugin template %q in %s\n", *tmpl, id, target)
	})
}

func cmdPluginLink(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("plugin link", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "plugin link"); err != nil {
		return err
	}
	reg, err := plugin.NewRegistry(e.home)
	if err != nil {
		return err
	}
	inst, err := plugin.Link(reg, pos[0], e.stopRunningPluginBeforeMutate)
	if err != nil {
		return err
	}
	if len(inst.Manifest.Contributes.Skills) > 0 {
		if err := plugin.SyncPluginSkills("", inst); err != nil {
			fmt.Fprintf(e.errOut, "posse: warning: failed to sync skills for %s: %v\n", inst.Manifest.ID, err)
		}
	}
	e.reloadDaemonPlugins(inst.Manifest.ID)
	return e.emit(map[string]any{"id": inst.Manifest.ID, "dir": inst.Dir, "target": inst.LinkTarget}, func() {
		fmt.Fprintf(e.out, "Linked plugin %s -> %s\n", inst.Manifest.ID, inst.LinkTarget)
	})
}

func cmdPluginInstall(e *env, args []string) error {
	fs := flag.NewFlagSet("plugin install", flag.ContinueOnError)
	sha := fs.String("sha256", "", "expected sha256 for local archive")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "plugin install"); err != nil {
		return err
	}
	src := pos[0]
	reg, err := plugin.NewRegistry(e.home)
	if err != nil {
		return err
	}
	var inst plugin.Installed
	if fi, serr := os.Stat(src); serr == nil {
		if fi.IsDir() {
			inst, err = plugin.InstallFromDir(reg, src, "local", e.stopRunningPluginBeforeMutate)
		} else {
			inst, err = plugin.InstallFromArchive(reg, src, *sha, "local", e.stopRunningPluginBeforeMutate)
		}
	} else {
		// 优先按官方目录 ID 按需下载安装（GitHub Releases + Ed25519 验签），否则尝试 GitHub 仓库或压缩包 URL。
		var found *plugin.OfficialEntry
		for _, item := range plugin.OfficialCatalog() {
			if item.ID == src {
				cp := item
				found = &cp
				break
			}
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if found != nil {
			inst, err = plugin.InstallOfficial(ctx, reg, *found, "", nil, e.stopRunningPluginBeforeMutate)
		} else if _, _, uerr := plugin.ResolveInstallURL(src); uerr == nil {
			inst, err = plugin.InstallFromURL(ctx, reg, src, nil, e.stopRunningPluginBeforeMutate)
		} else {
			return fmt.Errorf("plugin source %q not found locally and not in official catalog", src)
		}
	}
	if err != nil {
		return err
	}
	if len(inst.Manifest.Contributes.Skills) > 0 {
		if err := plugin.SyncPluginSkills("", inst); err != nil {
			fmt.Fprintf(e.errOut, "posse: warning: failed to sync skills for %s: %v\n", inst.Manifest.ID, err)
		}
	}
	e.reloadDaemonPlugins(inst.Manifest.ID)
	return e.emit(map[string]any{"id": inst.Manifest.ID, "version": inst.Manifest.Version, "dir": inst.Dir}, func() {
		fmt.Fprintf(e.out, "Installed plugin %s (%s)\n", inst.Manifest.ID, inst.Manifest.Version)
	})
}

func cmdPluginUpdate(e *env, args []string) error {
	fs := flag.NewFlagSet("plugin update", flag.ContinueOnError)
	checkOnly := fs.Bool("check", false, "only check for available updates without installing")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	targetID := ""
	if len(pos) > 0 {
		targetID = pos[0]
	}
	reg, err := plugin.NewRegistry(e.home)
	if err != nil {
		return err
	}
	installed := reg.List()
	if targetID != "" {
		var filtered []plugin.Installed
		for _, p := range installed {
			if p.Manifest.ID == targetID {
				filtered = append(filtered, p)
				break
			}
		}
		if len(filtered) == 0 {
			return fmt.Errorf("plugin %q is not installed", targetID)
		}
		target := filtered[0]
		if target.State.Source == "link" || target.IsSymlink {
			return e.emit(map[string]any{
				"updates": []any{},
				"updated": []any{},
				"skipped": []map[string]string{{"id": targetID, "reason": "linked"}},
			}, func() {
				fmt.Fprintf(e.out, "Skipped %s (linked local plugin; unlink before updating).\n", targetID)
			})
		}
		if !plugin.IsOfficialID(target.Manifest.ID) {
			return e.emit(map[string]any{
				"updates": []any{},
				"updated": []any{},
				"skipped": []map[string]string{{"id": targetID, "reason": "not_official"}},
			}, func() {
				fmt.Fprintf(e.out, "Skipped %s (not an official plugin).\n", targetID)
			})
		}
		installed = filtered
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	catalog := plugin.OfficialCatalog()
	updates, err := plugin.CheckOfficialUpdates(ctx, installed, catalog, "", nil)
	if err != nil {
		return err
	}
	if len(updates) == 0 {
		return e.emit(map[string]any{"updates": []any{}, "updated": []any{}}, func() {
			fmt.Fprintln(e.out, "All official plugins are up to date.")
		})
	}

	type updateItem struct {
		ID      string `json:"id"`
		From    string `json:"from"`
		To      string `json:"to"`
		Updated bool   `json:"updated"`
	}
	currentVer := map[string]string{}
	for _, p := range installed {
		currentVer[p.Manifest.ID] = p.Manifest.Version
	}
	entryByID := map[string]plugin.OfficialEntry{}
	for _, item := range catalog {
		entryByID[item.ID] = item
	}

	ids := make([]string, 0, len(updates))
	for id := range updates {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	items := make([]updateItem, 0, len(ids))
	updatedIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		rm := updates[id]
		item := updateItem{ID: id, From: currentVer[id], To: rm.Version}
		if !*checkOnly {
			entry, ok := entryByID[id]
			if !ok {
				continue
			}
			inst, uerr := plugin.InstallOfficial(ctx, reg, entry, "", nil, e.stopRunningPluginBeforeMutate)
			if uerr != nil {
				return uerr
			}
			if len(inst.Manifest.Contributes.Skills) > 0 {
				if serr := plugin.SyncPluginSkills("", inst); serr != nil {
					fmt.Fprintf(e.errOut, "posse: warning: failed to sync skills for %s: %v\n", inst.Manifest.ID, serr)
				}
			}
			e.reloadDaemonPlugins(inst.Manifest.ID)
			item.To = inst.Manifest.Version
			item.Updated = true
			updatedIDs = append(updatedIDs, id)
		}
		items = append(items, item)
	}
	return e.emit(map[string]any{"updates": items, "updated": updatedIDs}, func() {
		for _, it := range items {
			if it.Updated {
				fmt.Fprintf(e.out, "Updated %s: %s -> %s\n", it.ID, it.From, it.To)
			} else {
				fmt.Fprintf(e.out, "Update available for %s: %s -> %s\n", it.ID, it.From, it.To)
			}
		}
	})
}

func cmdPluginList(e *env, args []string) error {
	if _, err := parse(flag.NewFlagSet("plugin list", flag.ContinueOnError), args); err != nil {
		return err
	}
	type row struct {
		ID      string `json:"id"`
		Version string `json:"version"`
		Runtime string `json:"runtime"`
		Enabled bool   `json:"enabled"`
		Running bool   `json:"running"`
		Source  string `json:"source,omitempty"`
		Error   string `json:"error,omitempty"`
	}
	var rows []row
	official := plugin.OfficialCatalog()
	if e.host != "" {
		// 指定 --host 时必须经 host.call 查询远端宿主的插件列表，绝不能静默回读本机目录。
		var resp struct {
			Plugins []struct {
				ID          string               `json:"id"`
				Version     string               `json:"version"`
				RuntimeType string               `json:"runtimeType"`
				Enabled     bool                 `json:"enabled"`
				Source      string               `json:"source"`
				LoadErr     string               `json:"loadErr"`
				Status      plugin.RuntimeStatus `json:"status"`
			} `json:"plugins"`
			Official []plugin.OfficialEntry `json:"official"`
		}
		if err := e.call("plugin.list", nil, &resp); err != nil {
			return err
		}
		rows = make([]row, 0, len(resp.Plugins))
		for _, p := range resp.Plugins {
			rows = append(rows, row{
				ID:      p.ID,
				Version: p.Version,
				Runtime: p.RuntimeType,
				Enabled: p.Enabled,
				Running: p.Status.Running,
				Source:  p.Source,
				Error:   p.LoadErr,
			})
		}
		if len(resp.Official) > 0 {
			official = resp.Official
		}
	} else {
		reg, err := plugin.NewRegistry(e.home)
		if err != nil {
			return err
		}
		list := reg.List()
		running := map[string]plugin.RuntimeStatus{}
		if e.daemonUp() {
			var resp struct {
				Plugins []struct {
					ID     string               `json:"id"`
					Status plugin.RuntimeStatus `json:"status"`
				} `json:"plugins"`
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if rpc.Call(ctx, e.socket, "plugin.list", nil, &resp) == nil {
				for _, it := range resp.Plugins {
					running[it.ID] = it.Status
				}
			}
			cancel()
		}
		rows = make([]row, 0, len(list))
		for _, p := range list {
			st := running[p.Manifest.ID]
			rows = append(rows, row{
				ID:      p.Manifest.ID,
				Version: p.Manifest.Version,
				Runtime: p.Manifest.EffectiveRuntimeType(),
				Enabled: p.State.Enabled,
				Running: st.Running,
				Source:  p.State.Source,
				Error:   p.LoadErr,
			})
		}
	}
	return e.emit(map[string]any{"plugins": rows, "official": official}, func() {
		if len(rows) == 0 {
			fmt.Fprintln(e.out, "No plugins installed.")
			return
		}
		tw := tabwriter.NewWriter(e.out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tVERSION\tRUNTIME\tSTATE\tSOURCE")
		for _, r := range rows {
			state := "disabled"
			if r.Error != "" {
				state = "error"
			} else if r.Enabled {
				if r.Running {
					state = "running"
				} else {
					state = "enabled"
				}
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.ID, r.Version, r.Runtime, state, r.Source)
		}
		tw.Flush()
	})
}

func cmdPluginSetEnabled(enabled bool) func(*env, []string) error {
	name := "plugin disable"
	if enabled {
		name = "plugin enable"
	}
	return func(e *env, args []string) error {
		pos, err := parse(flag.NewFlagSet(name, flag.ContinueOnError), args)
		if err != nil {
			return err
		}
		if err := need(pos, 1, name); err != nil {
			return err
		}
		id := pos[0]
		reg, err := plugin.NewRegistry(e.home)
		if err != nil {
			return err
		}
		inst, ok := reg.Get(id)
		if !ok {
			return fmt.Errorf("plugin %q not found", id)
		}
		if !enabled {
			_ = e.stopRunningPluginBeforeMutate(id)
		}
		if err := reg.UpdateEntry(id, func(es *plugin.EntryState) {
			es.Enabled = enabled
			if enabled {
				es.ApprovedCapabilities = append([]string{}, inst.Manifest.HostCapabilities...)
			}
		}); err != nil {
			return err
		}
		if updated, ok := reg.Get(id); ok && len(updated.Manifest.Contributes.Skills) > 0 {
			if enabled {
				_ = plugin.SyncPluginSkills("", updated)
			} else {
				_ = plugin.RemovePluginSkills("", updated)
			}
		}
		e.reloadDaemonPlugins(id)
		return e.emit(map[string]any{"id": id, "enabled": enabled}, func() {
			if enabled {
				fmt.Fprintf(e.out, "Enabled plugin %s\n", id)
			} else {
				fmt.Fprintf(e.out, "Disabled plugin %s\n", id)
			}
		})
	}
}

func cmdPluginRemove(e *env, args []string) error {
	fs := flag.NewFlagSet("plugin remove", flag.ContinueOnError)
	purge := fs.Bool("purge", false, "also remove plugin persistent data directory")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "plugin remove"); err != nil {
		return err
	}
	id := pos[0]
	reg, err := plugin.NewRegistry(e.home)
	if err != nil {
		return err
	}
	inst, ok := reg.Get(id)
	if !ok {
		return fmt.Errorf("plugin %q not found", id)
	}
	_ = e.stopRunningPluginBeforeMutate(id)
	if len(inst.Manifest.Contributes.Skills) > 0 {
		_ = plugin.RemovePluginSkills("", inst)
	}
	if err := os.RemoveAll(inst.Dir); err != nil {
		return err
	}
	if *purge && inst.DataDir != "" {
		_ = os.RemoveAll(inst.DataDir)
	}
	if err := reg.RemoveEntry(id); err != nil {
		return err
	}
	e.reloadDaemonPlugins(id)
	return e.emit(map[string]any{"id": id, "purged": *purge}, func() {
		fmt.Fprintf(e.out, "Removed plugin %s\n", id)
	})
}

func cmdPluginReload(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("plugin reload", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	id := ""
	if len(pos) > 0 {
		id = pos[0]
	}
	if e.host != "" || e.daemonUp() {
		if err := e.call("plugin.reload", map[string]string{"id": id}, nil); err != nil {
			return err
		}
	}
	return e.emit(map[string]any{"reloaded": true, "id": id}, func() {
		if id != "" {
			fmt.Fprintf(e.out, "Reloaded plugin %s\n", id)
		} else {
			fmt.Fprintln(e.out, "Reloaded plugins")
		}
	})
}

func cmdPluginDump(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("plugin dump", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	id := ""
	if len(pos) > 0 {
		id = pos[0]
	}
	reg, err := plugin.NewRegistry(e.home)
	if err != nil {
		return err
	}
	entries := reg.Dump(id)
	return e.emit(map[string]any{"plugins": entries}, func() {
		if len(entries) == 0 {
			fmt.Fprintln(e.out, "No matching plugins.")
			return
		}
		for _, it := range entries {
			fmt.Fprintf(e.out, "%s (%s) active=%v runtime=%s dir=%s\n", it.ID, it.Version, it.Active, it.Runtime, it.Dir)
			for k, v := range it.Settings {
				fmt.Fprintf(e.out, "  setting %s = %v (from %s)\n", k, v, it.SettingSources[k])
			}
			if it.LoadErr != "" {
				fmt.Fprintf(e.out, "  error: %s\n", it.LoadErr)
			}
		}
	})
}

func cmdPluginDoctor(e *env, args []string) error {
	if _, err := parse(flag.NewFlagSet("plugin doctor", flag.ContinueOnError), args); err != nil {
		return err
	}
	reg, err := plugin.NewRegistry(e.home)
	if err != nil {
		return err
	}
	issues := reg.Doctor()
	return e.emit(map[string]any{"issues": issues}, func() {
		if len(issues) == 0 {
			fmt.Fprintln(e.out, "All plugins healthy.")
			return
		}
		for _, is := range issues {
			fmt.Fprintf(e.out, "[%s] %s: %s\n", is.Severity, is.PluginID, is.Message)
		}
	})
}

func cmdPluginLogs(e *env, args []string) error {
	fs := flag.NewFlagSet("plugin logs", flag.ContinueOnError)
	lines := fs.Int("lines", 100, "number of trailing lines")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "plugin logs"); err != nil {
		return err
	}
	logPath := plugin.LogPath(e.home, pos[0])
	raw, err := os.ReadFile(logPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("no logs found for plugin %q", pos[0])
		}
		return err
	}
	all := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if *lines > 0 && len(all) > *lines {
		all = all[len(all)-*lines:]
	}
	text := strings.Join(all, "\n")
	return e.emit(map[string]any{"id": pos[0], "path": logPath, "content": text}, func() {
		fmt.Fprintln(e.out, text)
	})
}

func cmdPluginConfigGet(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("plugin config get", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "plugin config get"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse plugin config get <id>")
	}
	reg, err := plugin.NewRegistry(e.home)
	if err != nil {
		return err
	}
	entries := reg.Dump(pos[0])
	if len(entries) == 0 {
		return fmt.Errorf("plugin %q not found", pos[0])
	}
	it := entries[0]
	return e.emit(map[string]any{"id": it.ID, "settings": it.Settings, "sources": it.SettingSources}, func() {
		if len(it.Settings) == 0 {
			fmt.Fprintf(e.out, "(no settings for plugin %s)\n", it.ID)
			return
		}
		keys := slices.Collect(maps.Keys(it.Settings))
		slices.Sort(keys)
		for _, k := range keys {
			fmt.Fprintf(e.out, "%s = %v (from %s)\n", k, it.Settings[k], it.SettingSources[k])
		}
	})
}

// parsePluginSettingValue 按 manifest 中声明的类型解析和校验单个设置值。
func parsePluginSettingValue(spec plugin.SettingSpec, raw string) (any, error) {
	switch spec.Type {
	case "bool":
		v, err := strconv.ParseBool(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("setting %q expects bool, got %q", spec.Key, raw)
		}
		return v, nil
	case "number":
		v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
		if err != nil {
			return nil, fmt.Errorf("setting %q expects number, got %q", spec.Key, raw)
		}
		if spec.Min != nil && v < *spec.Min {
			return nil, fmt.Errorf("setting %q must be >= %v", spec.Key, *spec.Min)
		}
		if spec.Max != nil && v > *spec.Max {
			return nil, fmt.Errorf("setting %q must be <= %v", spec.Key, *spec.Max)
		}
		return v, nil
	case "select":
		for _, opt := range spec.Options {
			if fmt.Sprint(opt) == raw {
				return opt, nil
			}
		}
		return nil, fmt.Errorf("setting %q value %q is not in allowed options", spec.Key, raw)
	default:
		return raw, nil
	}
}

// cmdPluginConfigSet 先读再合并插件设置并通过 plugin.setSettings 写回（整表替换，并发写入以最后一次为准）。
func cmdPluginConfigSet(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("plugin config set", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "plugin config set"); err != nil {
		return err
	}
	id := pos[0]
	reg, err := plugin.NewRegistry(e.home)
	if err != nil {
		return err
	}
	inst, ok := reg.Get(id)
	if !ok {
		return fmt.Errorf("plugin %q not found", id)
	}
	specs := map[string]plugin.SettingSpec{}
	for _, sp := range inst.Manifest.Contributes.Settings {
		specs[sp.Key] = sp
	}
	merged := map[string]any{}
	for k, v := range inst.State.Settings {
		merged[k] = v
	}
	for _, pair := range pos[1:] {
		k, raw, hasEq := strings.Cut(pair, "=")
		k = strings.TrimSpace(k)
		if !hasEq || k == "" {
			return fmt.Errorf("expected key=value, got %q", pair)
		}
		if len(specs) > 0 {
			sp, known := specs[k]
			if !known {
				return fmt.Errorf("unknown setting %q for plugin %q", k, id)
			}
			val, verr := parsePluginSettingValue(sp, raw)
			if verr != nil {
				return verr
			}
			merged[k] = val
		} else {
			merged[k] = raw
		}
	}
	var out map[string]bool
	return e.do("plugin.setSettings", map[string]any{"id": id, "settings": merged}, &out, func() {
		fmt.Fprintf(e.out, "updated settings for plugin %s\n", id)
	})
}

func cmdPluginDevices(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("plugin devices", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse plugin devices")
	}
	var out struct {
		Devices []plugin.DeviceInfo `json:"devices"`
	}
	return e.do("plugin.devices", nil, &out, func() {
		if len(out.Devices) == 0 {
			fmt.Fprintln(e.out, "no plugin devices")
			return
		}
		w := tabwriter.NewWriter(e.out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(w, "PLUGIN\tPLATFORM\tID\tSTATE\tKIND\tNAME")
		for _, d := range out.Devices {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", d.PluginID, d.Platform, d.ID, d.State, d.Kind, d.Name)
		}
		w.Flush()
	})
}

func cmdPluginDevice(e *env, args []string) error {
	fs := flag.NewFlagSet("plugin device", flag.ContinueOnError)
	payload := fs.String("payload", "", "optional JSON payload")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return need(nil, 2, "plugin device")
	}
	switch pos[1] {
	case "device.boot", "device.shutdown", "device.connect", "device.pair", "device.disconnect", "device.discover", "device.manage", "device.tool":
	default:
		return fmt.Errorf("unsupported device action %q", pos[1])
	}
	params := map[string]any{"pluginId": pos[0], "method": pos[1]}
	if p := strings.TrimSpace(*payload); p != "" {
		if !json.Valid([]byte(p)) {
			return fmt.Errorf("--payload must be valid JSON")
		}
		params["payload"] = json.RawMessage(p)
	}
	var res json.RawMessage
	return e.do("plugin.deviceAction", params, &res, func() {
		if len(res) == 0 {
			fmt.Fprintln(e.out, "ok")
			return
		}
		fmt.Fprintln(e.out, string(res))
	})
}

func cmdRunScript(e *env, args []string) error {
	if len(args) == 0 {
		list, err := plugin.DiscoverScripts(e.home)
		if err != nil {
			return err
		}
		return e.emit(map[string]any{"scripts": list}, func() {
			if len(list) == 0 {
				fmt.Fprintf(e.out, "No executable scripts in %s\n", plugin.ScriptsDir(e.home))
				return
			}
			for _, sc := range list {
				fmt.Fprintf(e.out, "%-20s %s\n", sc.Name, sc.Title)
			}
		})
	}
	name := args[0]
	sc, ok, err := plugin.FindScript(e.home, name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("script %q not found in %s", name, plugin.ScriptsDir(e.home))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runArgs := append([]string{}, args[1:]...)
	if e.json {
		runArgs = append(runArgs, "--json")
	}
	return plugin.RunScript(ctx, sc, plugin.ScriptRunOptions{
		Home:        e.home,
		Socket:      e.socket,
		WorkspaceID: os.Getenv("POSSE_WORKSPACE_ID"),
		TerminalID:  os.Getenv("POSSE_TERMINAL_ID"),
		Args:        runArgs,
		Stdin:       os.Stdin,
		Stdout:      e.out,
		Stderr:      e.errOut,
	})
}

// tryPluginCLI 在未命中 Posse 内置命令时尝试路由到已启用插件的 contributes.cli。
// 保留/回填被 cli.Main 全局剥离的 --json（并注入 POSSE_JSON=1），且不拦截二级 -h/--help。
func (e *env) tryPluginCLI(rest []string) (handled bool, code int) {
	if len(rest) == 0 {
		return false, 0
	}
	cmdName := rest[0]
	if plugin.ReservedCLICommands[cmdName] {
		return false, 0
	}
	reg, err := plugin.NewRegistry(e.home)
	if err != nil {
		return false, 0
	}
	inst, ok := reg.FindByCLI(cmdName)
	if !ok {
		// 若命中官方目录已知命令（如未安装 posse.ios / posse.android），输出明确安装引导
		if off, isOfficial := plugin.FindOfficialByCLI(cmdName); isOfficial {
			msg := fmt.Sprintf("the %q command is provided by official plugin %q (not installed); run \"posse plugin install %s\"", cmdName, off.ID, off.ID)
			return true, e.fail(errors.New(msg))
		}
		return false, 0
	}

	forwardArgs := append([]string{}, rest[1:]...)
	if e.json {
		forwardArgs = append(forwardArgs, "--json")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch inst.Manifest.EffectiveRuntimeType() {
	case plugin.RuntimeExec:
		binPath, err := plugin.ResolveInside(inst.Dir, inst.Manifest.Runtime.Command)
		if err != nil {
			return true, e.fail(err)
		}
		execArgs := append(append([]string{}, inst.Manifest.Runtime.Args...), forwardArgs...)
		cmd := exec.CommandContext(ctx, binPath, execArgs...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = e.out
		cmd.Stderr = e.errOut
		envVars := append([]string{}, os.Environ()...)
		envVars = append(envVars,
			"POSSE_HOME="+e.home,
			"POSSE_SOCKET="+e.socket,
			"POSSE_PLUGIN_ID="+inst.Manifest.ID,
			"POSSE_PLUGIN_DIR="+inst.Dir,
			"POSSE_PLUGIN_DATA="+inst.DataDir,
			"POSSE_CLI_COMMAND="+cmdName,
		)
		if e.json {
			envVars = append(envVars, "POSSE_JSON=1")
		}
		cmd.Env = envVars
		if err := cmd.Run(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				return true, ee.ExitCode()
			}
			return true, e.fail(err)
		}
		return true, 0

	case plugin.RuntimeRPC:
		cwd, _ := os.Getwd()
		var stdinText string
		if len(forwardArgs) > 0 && forwardArgs[0] == "batch" {
			if fi, err := os.Stdin.Stat(); err == nil && (fi.Mode()&os.ModeCharDevice) == 0 {
				if b, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20)); err == nil {
					stdinText = string(b)
				}
			}
		}
		var out struct {
			Stdout   string `json:"stdout"`
			Stderr   string `json:"stderr"`
			ExitCode int    `json:"exitCode"`
		}
		if err := e.call("plugin.cliExec", map[string]any{
			"pluginId":    inst.Manifest.ID,
			"command":     cmdName,
			"args":        forwardArgs,
			"json":        e.json,
			"stdin":       stdinText,
			"workspaceId": os.Getenv("POSSE_WORKSPACE_ID"),
			"terminalId":  os.Getenv("POSSE_TERMINAL_ID"),
			"cwd":         cwd,
		}, &out); err != nil {
			return true, e.fail(err)
		}
		if out.Stdout != "" {
			fmt.Fprint(e.out, out.Stdout)
		}
		if out.Stderr != "" {
			fmt.Fprint(e.errOut, out.Stderr)
		}
		return true, out.ExitCode

	default:
		return true, e.fail(fmt.Errorf("plugin %q cli command %q has no executable runtime", inst.Manifest.ID, cmdName))
	}
}

// runMain 供测试注入自定义 stdio。
func runMainForTest(args []string, home string, out, errOut *strings.Builder) int {
	e := &env{home: home, socket: filepath.Join(home, "possed.sock"), out: out, errOut: errOut}
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		if a == "--json" {
			e.json = true
			continue
		}
		if a == "--host" {
			if i+1 >= len(args) {
				return e.fail(errors.New("flag --host needs a value"))
			}
			i++
			e.host = strings.TrimSpace(args[i])
			continue
		}
		if v, ok := strings.CutPrefix(a, "--host="); ok {
			e.host = strings.TrimSpace(v)
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) == 0 || rest[0] == "help" || rest[0] == "-h" || rest[0] == "--help" {
		usage(e.out)
		return 0
	}
	cmd, cargs := lookup(rest)
	if cmd == nil {
		if handled, code := e.tryPluginCLI(rest); handled {
			return code
		}
		fmt.Fprintf(e.errOut, "posse: unknown command %q\n", strings.Join(rest, " "))
		return 2
	}
	if wantsHelp(cargs) && cmd.name != "run" {
		fmt.Fprintf(e.out, "Usage: posse %s\n\n%s\n", cmd.usage(), cmd.summary)
		return 0
	}
	if e.host != "" && !allowsRemoteHost(cmd.name) {
		return e.fail(fmt.Errorf("command %q does not support --host (local-only)", cmd.name))
	}
	if err := cmd.run(e, cargs); err != nil {
		return e.fail(err)
	}
	return 0
}
