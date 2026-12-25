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
	schedShareMaxBytes   = 512 << 10
	schedMaxPreviewPaths = 10
)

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
	Memory string `json:"memory,omitempty"`
	Hints  *struct {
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

func (a *app) copyScheduleShareJSON(sc scheduleInfo) {
	r := a.request()
	if r.client == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
		var raw json.RawMessage
		err := r.invoke(ctx, "schedule.export", map[string]any{"id": sc.ID}, &raw)
		cancel()
		r.update(func() {
			if err != nil {
				a.err = errtext.Text(err)
				return
			}
			pretty, merr := json.MarshalIndent(raw, "", "  ")
			if merr != nil {
				pretty = raw
			}
			writeTextClipboard(string(pretty) + "\n")
			a.toasts = append(a.toasts, ui.Toast{Title: appL().SchedCopiedToast(), Type: "success"})
		})
	}()
}

func (a *app) exportScheduleToFile(sc scheduleInfo) {
	r := a.request()
	if r.client == nil {
		return
	}
	defName := scheduleExportFileName(sc.Name)
	defPath := defName
	if home, err := os.UserHomeDir(); err == nil {
		defPath = filepath.Join(home, "Downloads", defName)
	}
	m := appL()
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
		var raw json.RawMessage
		err := r.invoke(ctx, "schedule.export", map[string]any{"id": sc.ID}, &raw)
		cancel()
		if err != nil {
			r.update(func() { a.err = errtext.Text(err) })
			return
		}
		pretty, merr := json.MarshalIndent(raw, "", "  ")
		if merr != nil {
			pretty = raw
		}
		pretty = append(pretty, '\n')
		r.update(func() {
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
				// 写盘放后台协程，避免主线程阻塞
				go func() {
					werr := os.WriteFile(dst, pretty, 0o600)
					r.update(func() {
						if werr != nil {
							a.err = errtext.Text(werr)
							return
						}
						a.toasts = append(a.toasts, ui.Toast{Title: appL().SchedExportedToast(filepath.Base(dst)), Type: "success"})
					})
				}()
			})
		})
	}()
}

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
	gen := s.importGen
	params := map[string]any{
		"bundle":    json.RawMessage(strings.TrimSpace(s.importRaw)),
		"workspace": w.ID,
		"name":      strings.TrimSpace(s.importName),
		"roleMode":  roleMode,
		"enabled":   false,
	}
	s.importErr = ""
	s.importBusy = true
	r := a.request()
	go func() {
		var out struct {
			Schedule   scheduleInfo `json:"schedule"`
			RoleAction string       `json:"roleAction,omitempty"`
			RoleName   string       `json:"roleName,omitempty"`
			Warnings   []string     `json:"warnings,omitempty"`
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
	anchoredDialog(openSig, 0.06, func(panel ui.Element) {
		c := ui.Current()
		panel.Key("schedule-import-dialog").Style(style.Width(560))

		formRev := ui.NewSignal(uint64(0))
		bumpForm := func() { formRev.Update(func(n uint64) uint64 { return n + 1 }) }

		type importDialogKey struct {
			importing    bool
			gen          uint64
			busy         bool
			canWrite     bool
			workspace    string
			wsSig        string
			roleMode     int
			importErr    string
			theme        *ui.Theme
			locale       string
			reduceMotion bool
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
				importing:    true,
				gen:          s.importGen,
				busy:         s.importBusy,
				canWrite:     a.request().canWrite(),
				workspace:    s.importWorkspace,
				wsSig:        wsB.String(),
				roleMode:     s.importRoleMode,
				importErr:    s.importErr,
				theme:        curTheme(),
				locale:       c.Locale(),
				reduceMotion: reduceMotion(c),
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

			ui.ScrollView().Key("schedule-import-fields").TrackScroll(a.scrollSlot("sched-import", "")).Style(style.MinHeight(0), style.Shrink(1), style.Gap(12), style.Margin(0, -12, 0, 0), style.Padding(0, 12, 0, 0)).Children(func() {
				chooseWorkspaceTitle(&s.importWorkspace, a.workspaceChoices(m, a.workspaces), a.markDirty)
				fieldAreaSig(rawSig, m.SchedImportPasteHint(), 120).Key("sched-import-raw")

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
					ui.Column().Style(style.Background(p.code), style.Radius(rControl), style.Padding(10, 12), style.Gap(6)).Children(func() {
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
