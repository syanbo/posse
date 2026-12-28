package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/cronx"
	"posse/internal/errtext"
	"posse/internal/store"
)

const (
	schedShareSchema     = "posse.schedule.v1"
	schedShareVersion    = 1
	schedShareMaxBytes   = 2 << 20
	schedMaxPreviewPaths = 10
)

type scheduleAssetCandidate struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"` // skill | script
	Label      string `json:"label"`
	SourcePath string `json:"sourcePath"`
	FileCount  int    `json:"fileCount"`
	Bytes      int    `json:"bytes"`
	Selected   bool   `json:"selected"`
}

type scheduleExportPreviewResult struct {
	ScheduleName   string                   `json:"scheduleName"`
	HasRole        bool                     `json:"hasRole,omitempty"`
	RoleName       string                   `json:"roleName,omitempty"`
	HasMemory      bool                     `json:"hasMemory,omitempty"`
	MemoryBytes    int                      `json:"memoryBytes,omitempty"`
	Skills         []scheduleAssetCandidate `json:"skills,omitempty"`
	Scripts        []scheduleAssetCandidate `json:"scripts,omitempty"`
	UnbundledPaths []string                 `json:"unbundledPaths,omitempty"`
}

type scheduleBundleFilePreview struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	Executable bool   `json:"executable,omitempty"`
}

type scheduleBundleSkillPreview struct {
	Name  string                      `json:"name"`
	Files []scheduleBundleFilePreview `json:"files"`
}

type scheduleBundlePreview struct {
	Schema   string `json:"schema"`
	Version  int    `json:"version"`
	Schedule struct {
		Name          string `json:"name"`
		Expr          string `json:"expr"`
		Timezone      string `json:"timezone"`
		WorkspaceMode string `json:"workspaceMode"`
		SessionMode   string `json:"sessionMode"`
		Agent         string `json:"agent"`
		Permission    string `json:"permission"`
		PrecheckCmd   string `json:"precheckCmd"`
		Prompt        string `json:"prompt"`
	} `json:"schedule"`
	Role *struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Agent       string `json:"agent"`
		Permission  string `json:"permission"`
		Soul        string `json:"soul"`
	} `json:"role,omitempty"`
	Skills  []scheduleBundleSkillPreview `json:"skills,omitempty"`
	Scripts []scheduleBundleFilePreview  `json:"scripts,omitempty"`
	Memory  string                       `json:"memory,omitempty"`
	Hints   *struct {
		ProjectName        string   `json:"projectName,omitempty"`
		WorkspaceName      string   `json:"workspaceName,omitempty"`
		HasLarkNotify      bool     `json:"hasLarkNotify,omitempty"`
		HadTrustedScripts  bool     `json:"hadTrustedScripts,omitempty"`
		DetectedLocalPaths []string `json:"detectedLocalPaths,omitempty"`
	} `json:"hints,omitempty"`
}

var schedLocalPathRe = regexp.MustCompile(`(?:/Users/[^\s"'` + "`" + `<>|;,)\]}]+|/home/[^\s"'` + "`" + `<>|;,)\]}]+|/root/[^\s"'` + "`" + `<>|;,)\]}]+|[A-Za-z]:[/\\]Users[/\\][^\s"'` + "`" + `<>|;,)\]}]+)`)

func isSchedPathLeftBoundary(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '"', '\'', '`', '(', '=', ',', ':', ';', '[', '{':
		return true
	default:
		return false
	}
}

type schedPreviewStatus int

const (
	schedPreviewEmpty schedPreviewStatus = iota
	schedPreviewOK
	schedPreviewInvalidJSON
	schedPreviewInvalidCron
)

func parseScheduleBundlePreview(raw string) (*scheduleBundlePreview, []string, schedPreviewStatus) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil, schedPreviewEmpty
	}
	// 兼容 CLI `--json` 外层信封 {"ok":true,"result":{...}}
	var env struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal([]byte(trimmed), &env); err == nil && env.OK && len(env.Result) > 0 {
		trimmed = strings.TrimSpace(string(env.Result))
	}
	var b scheduleBundlePreview
	if err := json.Unmarshal([]byte(trimmed), &b); err != nil {
		return nil, nil, schedPreviewInvalidJSON
	}
	if b.Schema != schedShareSchema || b.Version != schedShareVersion || strings.TrimSpace(b.Schedule.Name) == "" || strings.TrimSpace(b.Schedule.Prompt) == "" {
		return nil, nil, schedPreviewInvalidJSON
	}
	expr := cronx.NormalizePreset(b.Schedule.Expr)
	if _, err := cronx.Parse(expr); err != nil {
		return nil, nil, schedPreviewInvalidCron
	}
	if tz := strings.TrimSpace(b.Schedule.Timezone); tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return nil, nil, schedPreviewInvalidCron
		}
	}

	var paths []string
	seen := map[string]bool{}
	add := func(s string) {
		for _, loc := range schedLocalPathRe.FindAllStringIndex(s, -1) {
			if len(paths) >= schedMaxPreviewPaths {
				return
			}
			if loc[0] > 0 && !isSchedPathLeftBoundary(s[loc[0]-1]) {
				continue
			}
			p := strings.TrimRight(s[loc[0]:loc[1]], ".,:;")
			if p != "" && !seen[p] {
				seen[p] = true
				paths = append(paths, p)
			}
		}
	}
	add(b.Schedule.PrecheckCmd)
	add(b.Schedule.Prompt)
	if b.Role != nil {
		add(b.Role.Soul)
	}
	add(b.Memory)
	for _, sk := range b.Skills {
		for _, f := range sk.Files {
			add(f.Content)
		}
	}
	for _, sf := range b.Scripts {
		add(sf.Content)
	}
	if b.Hints != nil {
		for _, p := range b.Hints.DetectedLocalPaths {
			if len(paths) >= schedMaxPreviewPaths {
				break
			}
			if p != "" && !seen[p] {
				seen[p] = true
				paths = append(paths, p)
			}
		}
	}
	return &b, paths, schedPreviewOK
}

// previewEffectivePermission 返回导入后实际生效的权限及是否触发了 skip->ask 安全降级，避免预览与后端行为不一致。
func previewEffectivePermission(prev *scheduleBundlePreview, roleMode int) (perm string, downgraded bool) {
	if prev == nil || prev.Schedule.Agent == store.ScheduleAgentShell {
		return "", false
	}
	rawPerm := strings.ToLower(strings.TrimSpace(prev.Schedule.Permission))
	if prev.Role != nil && roleMode != 2 {
		rawPerm = strings.ToLower(strings.TrimSpace(prev.Role.Permission))
	}
	if rawPerm == store.SchedulePermSkip {
		return store.SchedulePermAsk, true
	}
	if rawPerm == store.SchedulePermReadOnly {
		return store.SchedulePermReadOnly, false
	}
	return store.SchedulePermAsk, false
}

func scheduleExportFileName(name string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(name) {
		switch {
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|':
			b.WriteByte('-')
		case r == ' ' || r == '\t' || r == '\n':
			b.WriteByte('-')
		default:
			b.WriteRune(r)
		}
	}
	s := strings.Trim(b.String(), "-.")
	if s == "" {
		s = "schedule"
	}
	return s + ".posse-schedule.json"
}

// --- 分享/导出定时任务弹窗

func (a *app) openScheduleExportDialog(sc scheduleInfo) {
	if !a.schedulesSupported() {
		return
	}
	s := &a.sched
	s.exporting = true
	s.exportLoading = true
	s.exportBusy = false
	s.exportGen++
	s.exportTarget = sc
	s.exportErr = ""
	s.exportIncludeMem = false
	s.exportPreview = nil
	s.exportSkills = map[string]bool{}
	s.exportScripts = map[string]bool{}

	gen := s.exportGen
	r := a.request()
	if r.client == nil {
		s.exportLoading = false
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
		var prev scheduleExportPreviewResult
		err := r.invoke(ctx, "schedule.exportPreview", map[string]any{"id": sc.ID}, &prev)
		cancel()
		r.update(func() {
			if !a.sched.exporting || a.sched.exportGen != gen {
				return
			}
			a.sched.exportLoading = false
			if err != nil {
				a.sched.exportErr = errtext.Text(err)
				return
			}
			a.sched.exportPreview = &prev
			a.sched.exportSkills = make(map[string]bool, len(prev.Skills))
			for _, sk := range prev.Skills {
				a.sched.exportSkills[sk.ID] = sk.Selected
			}
			a.sched.exportScripts = make(map[string]bool, len(prev.Scripts))
			for _, sf := range prev.Scripts {
				a.sched.exportScripts[sf.ID] = sf.Selected
			}
		})
	}()
}

func (a *app) closeScheduleExportDialog() {
	s := &a.sched
	s.exporting = false
	s.exportLoading = false
	s.exportBusy = false
	s.exportGen++
	s.exportErr = ""
	s.exportPreview = nil
}

func (a *app) currentExportParams() map[string]any {
	s := &a.sched
	var skills, scripts []string
	if s.exportPreview != nil {
		for _, sk := range s.exportPreview.Skills {
			if s.exportSkills[sk.ID] {
				skills = append(skills, sk.ID)
			}
		}
		for _, sf := range s.exportPreview.Scripts {
			if s.exportScripts[sf.ID] {
				scripts = append(scripts, sf.ID)
			}
		}
	}
	return map[string]any{
		"id":             s.exportTarget.ID,
		"includeMemory":  s.exportIncludeMem,
		"includeSkills":  skills,
		"includeScripts": scripts,
	}
}

func (a *app) executeScheduleExport(toFile bool) {
	s := &a.sched
	if s.exportBusy || s.exportLoading {
		return
	}
	r := a.request()
	if r.client == nil {
		return
	}
	gen := s.exportGen
	params := a.currentExportParams()
	defName := scheduleExportFileName(s.exportTarget.Name)
	defPath := defName
	if home, err := os.UserHomeDir(); err == nil {
		defPath = filepath.Join(home, "Downloads", defName)
	}
	m := appL()
	s.exportBusy = true
	s.exportErr = ""
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 15*time.Second)
		var raw json.RawMessage
		err := r.invoke(ctx, "schedule.export", params, &raw)
		cancel()
		if err != nil {
			r.update(func() {
				if a.sched.exportGen != gen {
					return
				}
				a.sched.exportBusy = false
				a.sched.exportErr = errtext.Text(err)
			})
			return
		}
		pretty, merr := json.MarshalIndent(raw, "", "  ")
		if merr != nil {
			pretty = raw
		}
		pretty = append(pretty, '\n')
		if !toFile {
			r.update(func() {
				if a.sched.exportGen != gen {
					return
				}
				a.closeScheduleExportDialog()
				writeTextClipboard(string(pretty))
				a.toasts = append(a.toasts, ui.Toast{Title: appL().SchedCopiedToast(), Type: "success"})
			})
			return
		}
		r.update(func() {
			if a.sched.exportGen != gen {
				return
			}
			a.sched.exportBusy = false
			a.inDialog(func() []string {
				dst, serr := saveDialog(mygo.SaveDialogOptions{
					Parent:            a.win,
					Title:             m.SchedExportFile(),
					DefaultPath:       defPath,
					Filters:           []mygo.FileFilter{{Name: "Posse Schedule JSON", Extensions: []string{"json"}}},
					CreateDirectories: true,
				})
				if serr != nil || dst == "" {
					return nil
				}
				return []string{dst}
			}, func(got []string) {
				if !r.current() || len(got) == 0 || got[0] == "" {
					return
				}
				dst := got[0]
				go func() {
					werr := os.WriteFile(dst, pretty, 0o600)
					r.update(func() {
						if werr != nil {
							a.err = errtext.Text(werr)
							return
						}
						if a.sched.exporting && a.sched.exportGen == gen {
							a.closeScheduleExportDialog()
						}
						a.toasts = append(a.toasts, ui.Toast{Title: appL().SchedExportedToast(filepath.Base(dst)), Type: "success"})
					})
				}()
			})
		})
	}()
}

func (a *app) scheduleExportDialog() {
	s := &a.sched
	openSig := a.dialogOpenSig(&s.exporting)
	anchoredDialog(openSig, 0.08, func(panel ui.Element) {
		c := ui.Current()
		panel.Key("schedule-export-dialog").Style(style.Width(540))

		type exportDialogKey struct {
			exporting    bool
			gen          uint64
			loading      bool
			busy         bool
			hasPreview   bool
			includeMem   bool
			errMsg       string
			selSig       string
			theme        *ui.Theme
			locale       string
			reduceMotion bool
		}
		ui.DynamicOn(func() exportDialogKey {
			a.sigs.track()
			if !s.exporting {
				return exportDialogKey{}
			}
			var sb strings.Builder
			if s.exportPreview != nil {
				for _, sk := range s.exportPreview.Skills {
					if s.exportSkills[sk.ID] {
						sb.WriteString("k:")
						sb.WriteString(sk.ID)
						sb.WriteByte(';')
					}
				}
				for _, sf := range s.exportPreview.Scripts {
					if s.exportScripts[sf.ID] {
						sb.WriteString("s:")
						sb.WriteString(sf.ID)
						sb.WriteByte(';')
					}
				}
			}
			return exportDialogKey{
				exporting:    true,
				gen:          s.exportGen,
				loading:      s.exportLoading,
				busy:         s.exportBusy,
				hasPreview:   s.exportPreview != nil,
				includeMem:   s.exportIncludeMem,
				errMsg:       s.exportErr,
				selSig:       sb.String(),
				theme:        curTheme(),
				locale:       c.Locale(),
				reduceMotion: reduceMotion(c),
			}
		}, func(k exportDialogKey) {
			if !k.exporting {
				return
			}
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()

			_, p := curPalette()
			m := L()
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Icon(iconExport).Style(style.FontSize(fsTitle), style.TextColor(style.Palette.Accent), style.NoShrink(true))
				titleText(m.SchedExportTitle(), fsTitle)
			})

			ui.ScrollView().Key("schedule-export-body").TrackScroll(a.scrollSlot("sched-export", "")).Style(style.MinHeight(0), style.Shrink(1), style.Gap(12), style.Margin(0, -dialogPad), style.Padding(2, dialogPad)).Children(func() {
				ui.Column().Style(style.Background(p.code), style.Radius(rControl), style.Padding(8, 12), style.Gap(4)).Children(func() {
					bodyText(s.exportTarget.Name, style.FontWeight(style.Weight(fwMedium)))
					if s.exportPreview != nil && s.exportPreview.HasRole {
						mutedText(m.SchedExportRoleIncluded(s.exportPreview.RoleName))
					} else if s.exportTarget.RoleName != "" {
						mutedText(m.SchedExportRoleIncluded(s.exportTarget.RoleName))
					}
				})

				if k.loading {
					mutedText(m.SchedExportScanning())
				}
				if k.errMsg != "" {
					smallText(k.errMsg, style.Palette.Danger)
				}

				if prev := s.exportPreview; prev != nil {
					if len(prev.Skills) > 0 {
						ui.Column().Style(style.Gap(6)).Children(func() {
							smallText(m.SchedExportSkillsSection(), style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)))
							for _, sk := range prev.Skills {
								sk := sk
								checked := s.exportSkills[sk.ID]
								sig := ui.NewSignal(checked)
								ui.Column().Key("exp-sk-"+sk.ID).Style(style.Background(p.code), style.Radius(rRow), style.Padding(8, 12), style.Gap(2)).Children(func() {
									ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
										ui.Checkbox(sig, sk.Label).OnChange(func() {
											s.exportSkills[sk.ID] = sig.Peek()
											a.markDirty()
										})
										ui.Spacer()
										mutedText(m.SchedExportAssetMeta(sk.FileCount, formatCompactBytes(int64(sk.Bytes))), style.FontFeatures("tnum"))
									})
									mutedText(sk.SourcePath, style.Font(monoFont), style.MaxLines(1))
								})
							}
						})
					}

					if len(prev.Scripts) > 0 {
						ui.Column().Style(style.Gap(6)).Children(func() {
							smallText(m.SchedExportScriptsSection(), style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)))
							for _, sf := range prev.Scripts {
								sf := sf
								checked := s.exportScripts[sf.ID]
								sig := ui.NewSignal(checked)
								ui.Column().Key("exp-sc-"+sf.ID).Style(style.Background(p.code), style.Radius(rRow), style.Padding(8, 12), style.Gap(2)).Children(func() {
									ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
										ui.Checkbox(sig, sf.Label).OnChange(func() {
											s.exportScripts[sf.ID] = sig.Peek()
											a.markDirty()
										})
										ui.Spacer()
										mutedText(formatCompactBytes(int64(sf.Bytes)), style.FontFeatures("tnum"))
									})
									mutedText(sf.SourcePath, style.Font(monoFont), style.MaxLines(1))
								})
							}
						})
					}

					if prev.HasMemory {
						ui.Checkbox(ptrSignal(&s.exportIncludeMem, a.markDirty), m.SchedExportIncludeMemory()+" ("+formatCompactBytes(int64(prev.MemoryBytes))+")").Key("exp-mem")
					}

					if len(prev.UnbundledPaths) > 0 {
						smallText(m.SchedExportUnbundledHint(len(prev.UnbundledPaths)), p.honey)
					}
				}

				mutedText(m.SchedExportSafetyNote())
			})

			dialogFooter(m.CommonCancel(), func() {
				a.closeScheduleExportDialog()
				openSig.Set(false)
				a.markDirty()
			}, func() {
				disabled := func() bool { return s.exportLoading || s.exportBusy }
				pressable(textButton(m.SchedCopyBundle()).Disabled(disabled)).OnClick(func() {
					a.executeScheduleExport(false)
					a.markDirty()
				})
				pressable(accentButton(m.SchedExportFile()).Disabled(disabled)).OnClick(func() {
					a.executeScheduleExport(true)
					a.markDirty()
				})
			})
		})
	})
}

// --- 导入定时任务弹窗

func (a *app) openScheduleImportDialog() {
	if !a.schedulesSupported() || !a.request().canWrite() {
		return
	}
	s := &a.sched
	s.importing = true
	s.importBusy = false
	s.importGen++
	s.importRaw = ""
	s.importErr = ""
	s.importName = ""
	s.importRoleMode = 0
	s.importSkillMode = 0
	s.importScripts = true
	s.importInspectKey = ""
	if w := a.workspace(a.selected); w != nil {
		s.importWorkspace = w.Label
	} else if len(a.workspaces) > 0 {
		s.importWorkspace = a.workspaces[0].Label
	} else {
		s.importWorkspace = ""
	}
}

func (a *app) closeScheduleImportDialog() {
	s := &a.sched
	s.importing = false
	s.importBusy = false
	s.importGen++
	s.importRaw = ""
	s.importErr = ""
	s.importInspectKey = ""
}

func (a *app) pickScheduleImportFile() {
	s := &a.sched
	gen := s.importGen
	r := a.request()
	m := appL()
	a.inDialog(func() []string {
		paths, err := openDialog(mygo.OpenDialogOptions{
			Parent:      a.win,
			Title:       m.SchedImportChooseFile(),
			ButtonLabel: m.SchedImportChooseFile(),
			Filters:     []mygo.FileFilter{{Name: "Posse Schedule JSON", Extensions: []string{"json"}}},
		})
		if err != nil || len(paths) == 0 {
			return nil
		}
		return paths
	}, func(got []string) {
		if !r.current() || len(got) == 0 || got[0] == "" || !a.sched.importing || a.sched.importGen != gen {
			return
		}
		src := got[0]
		// 后台先校验文件大小再读盘，防止选到超大 JSON 卡死 UI 主线程
		go func() {
			fi, err := os.Stat(src)
			if err != nil {
				r.update(func() {
					if a.sched.importing && a.sched.importGen == gen {
						a.sched.importErr = errtext.Text(err)
					}
				})
				return
			}
			if fi.Size() > schedShareMaxBytes {
				r.update(func() {
					if a.sched.importing && a.sched.importGen == gen {
						a.sched.importErr = appL().SchedImportFileTooLarge()
					}
				})
				return
			}
			data, err := os.ReadFile(src)
			r.update(func() {
				if !a.sched.importing || a.sched.importGen != gen {
					return
				}
				if err != nil {
					a.sched.importErr = errtext.Text(err)
					return
				}
				a.sched.importErr = ""
				a.sched.importInspectKey = ""
				a.sched.importRaw = string(data)
			})
		}()
	})
}

func (a *app) submitScheduleImport() {
	if !a.request().canWrite() || a.sched.importBusy {
		return
	}
	s := &a.sched
	w := a.workspaceByLabel(s.importWorkspace)
	if w == nil {
		return
	}
	if _, _, st := parseScheduleBundlePreview(s.importRaw); st != schedPreviewOK {
		return
	}
	roleMode := "reuse"
	switch s.importRoleMode {
	case 1:
		roleMode = "create"
	case 2:
		roleMode = "none"
	}
	skillMode := "bundle"
	switch s.importSkillMode {
	case 1:
		skillMode = "reuse"
	case 2:
		skillMode = "none"
	}
	gen := s.importGen
	params := map[string]any{
		"bundle":        json.RawMessage(strings.TrimSpace(s.importRaw)),
		"workspace":     w.ID,
		"name":          strings.TrimSpace(s.importName),
		"roleMode":      roleMode,
		"skillMode":     skillMode,
		"importScripts": s.importScripts,
		"enabled":       false,
	}
	s.importErr = ""
	s.importBusy = true
	r := a.request()
	go func() {
		var out struct {
			Schedule         scheduleInfo `json:"schedule"`
			RoleAction       string       `json:"roleAction,omitempty"`
			RoleName         string       `json:"roleName,omitempty"`
			InstalledSkills  []string     `json:"installedSkills,omitempty"`
			ReusedSkills     []string     `json:"reusedSkills,omitempty"`
			InstalledScripts []string     `json:"installedScripts,omitempty"`
			Warnings         []string     `json:"warnings,omitempty"`
		}
		err := r.call("schedule.import", params, &out, 15*time.Second)
		r.update(func() {
			if a.sched.importGen != gen {
				return
			}
			a.sched.importBusy = false
			if err != nil {
				a.sched.importErr = errtext.Text(err)
				return
			}
			a.closeScheduleImportDialog()
			toast := ui.Toast{Title: appL().SchedImportedToast(out.Schedule.Name), Type: "success"}
			if len(out.Warnings) > 0 {
				toast.Description = strings.Join(out.Warnings, "\n")
			}
			a.toasts = append(a.toasts, toast)
		})
		if err != nil {
			return
		}
		r.refresh()
		r.update(func() {
			if owner := a.rolesOwner(); owner != nil && out.RoleAction == "created" {
				owner.loadRoles()
			}
			a.refreshSelectedRoleUsage()
			if out.Schedule.ID != "" {
				a.openSchedule(out.Schedule.ID)
			}
		})
	}()
}

func (a *app) scheduleImportDialog() {
	s := &a.sched
	openSig := a.dialogOpenSig(&s.importing)
	anchoredDialog(openSig, 0.05, func(panel ui.Element) {
		c := ui.Current()
		panel.Key("schedule-import-dialog").Style(style.Width(580))

		formRev := ui.NewSignal(uint64(0))
		bumpForm := func() { formRev.Update(func(n uint64) uint64 { return n + 1 }) }

		type importDialogKey struct {
			importing     bool
			gen           uint64
			busy          bool
			canWrite      bool
			workspace     string
			wsSig         string
			roleMode      int
			skillMode     int
			importScripts bool
			inspectKey    string
			importErr     string
			theme         *ui.Theme
			locale        string
			reduceMotion  bool
		}
		ui.DynamicOn(func() importDialogKey {
			a.sigs.track()
			if !s.importing {
				return importDialogKey{}
			}
			var wsB strings.Builder
			for _, w := range a.workspaces {
				wsB.WriteString(w.ID)
				wsB.WriteByte(':')
				wsB.WriteString(w.Label)
				wsB.WriteByte('\n')
			}
			return importDialogKey{
				importing:     true,
				gen:           s.importGen,
				busy:          s.importBusy,
				canWrite:      a.request().canWrite(),
				workspace:     s.importWorkspace,
				wsSig:         wsB.String(),
				roleMode:      s.importRoleMode,
				skillMode:     s.importSkillMode,
				importScripts: s.importScripts,
				inspectKey:    s.importInspectKey,
				importErr:     s.importErr,
				theme:         curTheme(),
				locale:        c.Locale(),
				reduceMotion:  reduceMotion(c),
			}
		}, func(k importDialogKey) {
			if !k.importing {
				return
			}
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()

			_, p := curPalette()
			m := L()
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				titleText(m.SchedImportTitle(), fsTitle)
				ui.Spacer()
				pressable(textButton(m.SchedImportChooseFile())).OnClick(func() {
					a.pickScheduleImportFile()
				})
			})

			rawSig := ptrSignal(&s.importRaw, func() {
				if s.importErr != "" {
					s.importErr = ""
				}
				bumpForm()
			})
			nameSig := ptrSignal(&s.importName, bumpForm)

			ui.ScrollView().Key("schedule-import-fields").TrackScroll(a.scrollSlot("sched-import", "")).Style(style.MinHeight(0), style.Shrink(1), style.Gap(12), style.Margin(0, -dialogPad), style.Padding(2, dialogPad)).Children(func() {
				chooseWorkspaceTitle(&s.importWorkspace, a.workspaceChoices(m, a.workspaces), a.markDirty)
				fieldAreaSig(rawSig, m.SchedImportPasteHint(), 110).Key("sched-import-raw")

				if k.importErr != "" {
					smallText(k.importErr, style.Palette.Danger)
				}

				ui.DynamicOn(func() string {
					formRev.Get()
					return s.importRaw
				}, func(raw string) {
					prev, paths, st := parseScheduleBundlePreview(raw)
					switch st {
					case schedPreviewEmpty:
						return
					case schedPreviewInvalidJSON:
						smallText(m.SchedImportInvalid(), style.Palette.Danger)
						return
					case schedPreviewInvalidCron:
						smallText(m.SchedImportInvalidCron(), style.Palette.Danger)
						return
					}
					effPerm, downgraded := previewEffectivePermission(prev, s.importRoleMode)
					ui.Column().Style(style.Background(p.code), style.Radius(rControl), style.Padding(8, 12), style.Gap(8)).Children(func() {
						ui.Row().Style(style.Gap(8), style.Wrap(true), style.Align(style.Center)).Children(func() {
							scheduleAgentTile(prev.Schedule.Agent, smallIcon())
							bodyText(prev.Schedule.Name, style.FontWeight(style.Weight(fwMedium)))
							mutedText(prev.Schedule.Expr, style.Font(monoFont))
							if prev.Schedule.Timezone != "" {
								mutedText(prev.Schedule.Timezone, style.Font(monoFont))
							}
							if effPerm != "" {
								mutedText(schedulePermLabel(m, effPerm))
							}
						})
						if prev.Role != nil && prev.Schedule.Agent != store.ScheduleAgentShell {
							segmented(&s.importRoleMode, m.SchedImportRoleLabel(prev.Role.Name), m.SchedImportRoleReuse(), m.SchedImportRoleCreate(), m.SchedImportRoleNone()).OnChange(a.markDirty)
						}

						// 随包技能选项与逐文件源码审查
						if len(prev.Skills) > 0 {
							segmented(&s.importSkillMode, m.SchedImportSkillsLabel(len(prev.Skills)), m.SchedImportSkillBundle(), m.SchedImportSkillReuse(), m.SchedImportSkillNone()).OnChange(a.markDirty)
							ui.Column().Style(style.Gap(4)).Children(func() {
								for _, sk := range prev.Skills {
									for _, f := range sk.Files {
										key := "skill:" + sk.Name + "/" + f.Path
										label := sk.Name + "/" + f.Path
										content := f.Content
										a.scheduleImportAssetRow(key, label, content)
									}
								}
							})
						}

						// 随包脚本勾选与逐文件源码审查
						if len(prev.Scripts) > 0 {
							ui.Checkbox(ptrSignal(&s.importScripts, a.markDirty), m.SchedImportScriptsCheck(len(prev.Scripts))).Key("sched-import-scripts")
							ui.Column().Style(style.Gap(4)).Children(func() {
								for _, sf := range prev.Scripts {
									key := "script:" + sf.Path
									a.scheduleImportAssetRow(key, sf.Path, sf.Content)
								}
							})
						}

						if downgraded {
							smallText(m.SchedImportSkipDowngrade(), p.honey)
						}
						if len(paths) > 0 {
							smallText(m.SchedImportPathWarn(len(paths)), p.honey)
						}
						if prev.Hints != nil && prev.Hints.HadTrustedScripts {
							mutedText(m.SchedImportTrustedScriptsHint())
						}
						if prev.Hints != nil && prev.Hints.HasLarkNotify {
							mutedText(m.SchedImportLarkHint())
						}
					})
				})

				fieldInputSig(nameSig, m.SchedImportNameHint()).Key("sched-import-name")
			})

			ui.Watch(a.sigs.track, func(_, _ uint64) {
				if !s.importing {
					return
				}
				changed := false
				if rawSig.Peek() != s.importRaw {
					rawSig.Set(s.importRaw)
					changed = true
				}
				if nameSig.Peek() != s.importName {
					nameSig.Set(s.importName)
					changed = true
				}
				if changed {
					bumpForm()
				}
			})

			ready := func() bool {
				_, _, st := parseScheduleBundlePreview(s.importRaw)
				return !s.importBusy && a.request().canWrite() && a.workspaceByLabel(s.importWorkspace) != nil && st == schedPreviewOK
			}
			dialogFooter(m.CommonCancel(), func() {
				a.closeScheduleImportDialog()
				openSig.Set(false)
				a.markDirty()
			}, func() {
				pressable(accentButton(m.SchedImportSubmit()).Disabled(func() bool {
					formRev.Get()
					return !ready()
				})).OnClick(func() {
					if ready() {
						a.submitScheduleImport()
						a.markDirty()
					}
				})
			})
		})
	})
}

func (a *app) scheduleImportAssetRow(key, label, content string) {
	_, p := curPalette()
	m := L()
	expanded := a.sched.importInspectKey == key
	ui.Column().Key("imp-asset-"+key).Style(style.Background(p.card), style.Radius(rRow), style.Padding(6, 8), style.Gap(6)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			smallText(label, style.Palette.Text, style.Font(monoFont), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
			mutedText(formatCompactBytes(int64(len(content))), style.FontFeatures("tnum"), style.NoShrink(true))
			ui.Spacer()
			btnLbl := m.SchedImportInspectCode()
			if expanded {
				btnLbl = m.SchedImportHideCode()
			}
			pressable(textButton(btnLbl)).Style(style.NoShrink(true)).OnClick(func() {
				if a.sched.importInspectKey == key {
					a.sched.importInspectKey = ""
				} else {
					a.sched.importInspectKey = key
				}
				a.markDirty()
			})
		})
		if expanded {
			preview := truncate(content, 4000)
			ui.ScrollView().Style(style.MaxHeight(180), style.Background(p.code), style.Radius(rSmall), style.Padding(8, 12)).Children(func() {
				ui.Text(preview).Style(style.FontSize(fsSmall), style.Font(monoFont), style.LineHeight(1.4)).Selectable()
			})
		}
	})
}
