package app

import (
	"context"
	"maps"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
)

type setupTrustView struct {
	open          bool
	loading       bool
	busy          bool
	box           dialogBox
	projectID     string
	projectName   string
	scriptPath    string
	hash          string
	trustedHash   string
	content       string
	setupScript   string
	exists        bool
	trusted       bool
	err           string
	pendingCreate map[string]any
	scroll        *ui.ScrollState
}

type repoSetupInfoDTO struct {
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName"`
	Path        string `json:"path"`
	Exists      bool   `json:"exists"`
	Trusted     bool   `json:"trusted"`
	Hash        string `json:"hash"`
	TrustedHash string `json:"trustedHash"`
	Content     string `json:"content"`
	SetupScript string `json:"setupScript"`
}

func (s *setupTrustView) ensureScroll() *ui.ScrollState {
	if s.scroll == nil {
		s.scroll = ui.NewScrollState()
	}
	return s.scroll
}

// openSetupTrust 打开项目仓库初始化脚本（.posse/worktree-setup）的审阅与信任对话框。
// pendingCreate 非空时表示由新建 worktree 触发，信任或跳过后会自动续跑创建。
func (a *app) openSetupTrust(projectSel string, pendingCreate map[string]any) {
	st := &a.setupTrust
	st.box.reset()
	st.open = true
	st.loading = true
	st.busy = false
	st.err = ""
	st.projectID = projectSel
	st.projectName = projectSel
	if p := a.projectByID(projectSel); p != nil {
		st.projectName = p.Name
	}
	if pendingCreate != nil {
		st.pendingCreate = maps.Clone(pendingCreate)
	} else {
		st.pendingCreate = nil
	}
	a.markDirty()

	q := a.request()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var info repoSetupInfoDTO
		err := q.invoke(ctx, "project.setup_info", map[string]any{"project": projectSel}, &info)
		q.update(func() {
			if !st.open || st.projectID != projectSel {
				return
			}
			st.loading = false
			if err != nil {
				st.err = errtext.Text(err)
				return
			}
			st.applyInfo(info)
		})
	}()
}

func (s *setupTrustView) applyInfo(info repoSetupInfoDTO) {
	s.projectID = info.ProjectID
	s.projectName = info.ProjectName
	s.scriptPath = info.Path
	s.exists = info.Exists
	s.trusted = info.Trusted
	s.hash = info.Hash
	s.trustedHash = info.TrustedHash
	s.content = info.Content
	s.setupScript = info.SetupScript
}

func (a *app) trustRepoSetup(clear bool) {
	st := &a.setupTrust
	if st.busy || st.projectID == "" {
		return
	}
	st.busy = true
	st.err = ""
	projID := st.projectID
	hash := st.hash
	a.markDirty()

	q := a.request()
	m := L()
	go func() {
		params := map[string]any{"project": projID}
		if clear {
			params["clear"] = true
		} else {
			params["hash"] = hash
		}
		var out repoSetupInfoDTO
		err := q.call("project.trust_setup", params, &out, 10*time.Second)
		q.update(func() {
			st.busy = false
			if !st.open || st.projectID != projID {
				return
			}
			if err != nil {
				st.err = errtext.Text(err)
				return
			}
			st.applyInfo(out)
			if !clear && st.pendingCreate != nil {
				next := maps.Clone(st.pendingCreate)
				st.open = false
				st.pendingCreate = nil
				go q.createWorkspace(m, next)
			}
		})
	}()
}

func (a *app) skipRepoSetupOnce() {
	st := &a.setupTrust
	if st.busy || st.pendingCreate == nil {
		return
	}
	params := maps.Clone(st.pendingCreate)
	params["noSetup"] = true
	st.open = false
	st.pendingCreate = nil
	a.markDirty()
	q := a.request()
	m := L()
	go q.createWorkspace(m, params)
}

func (a *app) setupTrustDialog() {
	c := ui.Current()
	st := &a.setupTrust
	if !st.open {
		return
	}
	_, p := curPalette()
	m := L()
	box := &st.box
	box.min[0] = ui.Rect{W: 520, H: 300}
	openSig := ptrSignal(&st.open, a.markDirty)
	ui.Dialog(openSig, func(panel ui.Element) {
		panel.Style(style.MaxWidth(func() float32 { return max(c.Size().Get().Width-2*dialogMargin, 540) }))
		box.apply(panel)
		defer box.grips()

		col := ui.Column().Style(style.Gap(10))
		if !box.sized() {
			col.Style(style.Width(580))
		} else {
			col.Style(style.Grow(1), style.Shrink(1))
		}
		col.Children(func() {
			title := m.SetupTrustTitle()
			if st.projectName != "" {
				title = title + " · " + st.projectName
			}
			box.title(title)

			if st.loading {
				mutedText(m.SetupTrustLoading())
			} else {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					statusLabel := m.SetupTrustStatusMissing()
					statusColor := style.Palette.TextMuted
					if st.exists {
						if st.trusted {
							statusLabel = m.SetupTrustStatusTrusted()
							statusColor = p.sage
						} else {
							statusLabel = m.SetupTrustStatusUntrusted()
							statusColor = p.honey
						}
					}
					smallText(statusLabel, statusColor, style.FontWeight(fwBold))
					if st.hash != "" {
						short := st.hash
						if len(short) > 16 {
							short = short[:16]
						}
						mutedText("sha256:"+short, style.Font(monoFont))
					}
				})

				if strings.TrimSpace(st.setupScript) != "" {
					bodyText(m.SetupTrustOverrideNote(), style.TextColor(p.honey), style.LineHeight(1.45))
				}

				if !st.exists {
					bodyText(m.SetupTrustMissingHint(), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
				} else {
					bodyText(m.SetupTrustReviewHint(), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
					sv := ui.ScrollView().Key("setup-trust-code").TrackScroll(st.ensureScroll()).Style(
						style.Background(p.code),
						style.Radius(rSmall),
						style.Padding(10, 12),
					)
					if box.sized() {
						sv.Style(style.Grow(1), style.MinHeight(0))
					} else {
						sv.Style(style.MaxHeight(260))
					}
					sv.Children(func() {
						ui.Text(strings.TrimRight(st.content, "\n")).Style(
							style.Font(monoFont),
							style.FontSize(fsSmall),
							style.LineHeight(1.5),
						)
					})
				}
			}

			if st.err != "" {
				smallText(st.err, style.Palette.Danger, style.LineHeight(1.4))
			}

			dialogFooter(m.CommonClose(), func() {
				st.open = false
				st.pendingCreate = nil
				a.markDirty()
			}, func() {
				if st.loading {
					return
				}
				if st.trusted || st.trustedHash != "" {
					revoke := pressable(textButton(m.SetupTrustClear()))
					if st.busy {
						revoke.Style(ui.LiveOpacity(0.5))
					} else {
						revoke.OnClick(func() { a.trustRepoSetup(true) })
					}
				}
				if st.pendingCreate != nil {
					skip := pressable(textButton(m.SetupTrustSkipOnce()))
					if st.busy {
						skip.Style(ui.LiveOpacity(0.5))
					} else {
						skip.OnClick(func() { a.skipRepoSetupOnce() })
					}
				}
				if st.exists && !st.trusted {
					label := m.SetupTrustConfirm()
					if st.pendingCreate != nil {
						label = m.SetupTrustConfirmContinue()
					}
					okBtn := pressable(accentButton(label))
					if st.busy {
						okBtn.Style(ui.LiveOpacity(0.5))
					} else {
						okBtn.OnClick(func() { a.trustRepoSetup(false) })
					}
				}
			})
		})
	})
}
