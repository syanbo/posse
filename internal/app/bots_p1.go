package app

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/store"
	"posse/locales"
)

type roleDiscovered struct {
	SourceKind string    `json:"sourceKind"`
	SourcePath string    `json:"sourcePath"`
	Role       store.Bot `json:"role"`
	Soul       string    `json:"soul,omitempty"`
}

func appendUniqueTrimmed(dst []string, raw string) []string {
	v := strings.TrimSpace(raw)
	if v == "" || slices.Contains(dst, v) {
		return dst
	}
	return append(dst, v)
}

func nonNilStrings(src []string) []string {
	if len(src) == 0 {
		return []string{}
	}
	return slices.Clone(src)
}

// loadRepoRoles 异步扫描指定工作区目录内的仓库级角色定义（.posse/roles、.claude/agents、.cursor/agents）。
func (a *app) loadRepoRoles(wsID string, force bool) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || a.remoteHost() || wsID == "" {
		return
	}
	if owner.roles.repoWSID != wsID {
		owner.roles.repoRoles = nil
		owner.roles.repoLoaded = false
	} else if !force && owner.roles.repoLoaded {
		return
	}
	owner.roles.repoWSID = wsID
	owner.roles.repoLoaded = false
	owner.roles.repoSeq++
	seq := owner.roles.repoSeq
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out struct {
			Roles []roleDiscovered `json:"roles"`
		}
		err := client.Call(ctx, "bot.discover", map[string]any{"workspace": wsID}, &out)
		cancel()
		owner.update(func() {
			if owner.roles.repoSeq != seq {
				return
			}
			if err == nil {
				owner.roles.repoLoaded = true
				owner.roles.repoRoles = out.Roles
			} else {
				owner.roles.repoLoaded = false
				owner.roles.repoRoles = nil
			}
			owner.invalidateRolesWindow()
		})
	}()
}

// generateRoleFromPrompt 调用 daemon role.generate，按一句话描述自动填充新建角色表单。
func (a *app) generateRoleFromPrompt(m locales.Messages, locale string) {
	owner := a.rolesOwner()
	f := &owner.roles.form
	prompt := strings.TrimSpace(f.aiPrompt)
	if f.aiBusy || f.busy || owner.c == nil || prompt == "" {
		return
	}
	f.aiBusy = true
	f.aiNotice = ""
	f.err = ""
	formSeq := f.seq
	owner.roles.aiSeq++
	aiSeq := owner.roles.aiSeq
	lang := strings.TrimSpace(locale)
	if lang == "" {
		lang = "zh-Hans"
	}
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 95*time.Second)
		var out struct {
			Role      store.Bot `json:"role"`
			Soul      string    `json:"soul"`
			Generator string    `json:"generator"`
		}
		err := client.Call(ctx, "bot.generate", map[string]any{
			"prompt": prompt,
			"locale": lang,
		}, &out)
		cancel()
		owner.update(func() {
			if owner.roles.aiSeq != aiSeq || owner.roles.form.seq != formSeq || !owner.rolesWindowOpen() || owner.rolesWin.selectedBotID != roleDraftID {
				return
			}
			owner.roles.form.aiBusy = false
			if err != nil {
				owner.roles.form.err = errtext.Text(err)
				owner.invalidateRolesWindow()
				return
			}
			r := out.Role
			if r.Name != "" {
				owner.roles.form.name = r.Name
			}
			if r.Description != "" {
				owner.roles.form.desc = r.Description
			}
			if strings.TrimSpace(out.Soul) != "" {
				owner.roles.form.soul = out.Soul
				owner.roles.form.soulDirty = true
				owner.rolesWin.docTab = 0
			}
			if r.Agent != "" {
				owner.roles.form.agent = r.Agent
				owner.roles.form.model, owner.roles.form.modelLabel, owner.roles.form.effort = "", "", ""
				owner.roles.form.modelDirty = true
				owner.ensureAgentModels(r.Agent, false)
			}
			presetIdx := rolePolicyPresetIndex(r.Permission, r.Sandbox)
			owner.roles.form.permIdx = presetIdx
			owner.roles.form.origPermIdx = presetIdx
			owner.roles.form.origSandbox = r.Sandbox
			owner.roles.form.color = store.NormalizeBotColor(r.Color)
			owner.roles.form.writePaths = slices.Clone(r.WritePaths)
			owner.roles.form.aiNotice = m.BotsAIGenDone()
			owner.invalidateRolesWindow()
		})
	}()
}

// importRepoRole 将仓库发现的角色转存到本机全局角色库；若发生同名冲突则打开编辑态预填内容供用户改名保存。
func (a *app) importRepoRole(m locales.Messages, dr roleDiscovered) {
	owner := a.rolesOwner()
	if owner.roles.busy || owner.roles.form.busy || owner.c == nil {
		return
	}
	owner.roles.busy = true
	owner.roles.err = ""
	r := dr.Role
	params := map[string]any{
		"name":              strings.TrimSpace(r.Name),
		"description":       strings.TrimSpace(r.Description),
		"agent":             r.Agent,
		"model":             r.Model,
		"effort":            r.Effort,
		"permission":        r.Permission,
		"color":             store.NormalizeBotColor(r.Color),
		"writePaths":        slices.Clone(r.WritePaths),
		"readOnlyHosts":     slices.Clone(r.ReadOnlyHosts),
		"trustedScripts":    slices.Clone(r.TrustedScripts),
		"allowedMcpServers": slices.Clone(r.AllowedMCPServers),
		"allowedPlugins":    slices.Clone(r.AllowedPlugins),
	}
	if strings.TrimSpace(dr.Soul) != "" {
		params["soul"] = dr.Soul
	}
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var saved store.Bot
		err := client.Call(ctx, "bot.save", params, &saved)
		cancel()
		owner.update(func() {
			owner.roles.busy = false
			if err != nil {
				// 同名冲突或模型校验不通过时，预填进新建草稿供用户改名后保存
				if owner.rolesWindowOpen() {
					copyRole := dr.Role
					copyRole.ID = ""
					owner.startNewRoleDraftWithPrefill(&copyRole, dr.Soul)
					owner.roles.form.err = errtext.Text(err)
				} else {
					owner.roles.err = errtext.Text(err)
				}
				owner.invalidateAllWindows()
				return
			}
			if saved.ID != "" && !slices.ContainsFunc(owner.roles.list, func(x store.Bot) bool { return x.ID == saved.ID }) {
				owner.roles.list = append(owner.roles.list, saved)
			}
			owner.roles.notice = m.BotsRepoImported(saved.Name)
			owner.roles.noticeUntil = time.Now().Add(4 * time.Second)
			if owner.rolesWindowOpen() && saved.ID != "" {
				owner.rolesWin.tab = 0
				owner.selectRoleInWindow(saved.ID)
			}
			owner.loadRoles()
			owner.refresh()
			owner.invalidateAllWindows()
		})
	}()
}

// roleEditorCapabilitiesTab 渲染角色编辑器「能力与边界」页：文件可写路径、只读主机与受信脚本。
func (a *app) roleEditorCapabilitiesTab(m locales.Messages, f *roleFormState) {
	c := ui.Current()
	owner := a.rolesOwner()
	p := colors(currentTheme(c))

	ui.Column().Style(style.Gap(16)).Disabled(f.busy || f.aiBusy).Children(func() {
		// 1. 文件可写范围（仅非只读模式生效）
		if f.permIdx == 0 {
			ui.Column().Style(style.Gap(4)).Children(func() {
				ui.Text(m.BotsWritePathsLabel()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
				ui.Box().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(p.fill)).Children(func() {
					ui.Text(m.BotsWritePathsReadOnlyHint()).Style(style.FontSize(fsSmall), style.TextColor(p.faint))
				})
			})
		} else {
			ui.Column().Style(style.Gap(6)).Children(func() {
				roleChipListField(m, "role-wpath", m.BotsWritePathsLabel(), m.BotsWritePathsPlaceholder(), m.BotsWritePathsEmptyHint(), &f.writePaths, &f.newWritePath, owner.markRolesDirty)
				hintCol := p.faint
				if f.agent == "codex" || f.agent == "grok" || f.agent == "opencode" {
					hintCol = p.honey
				}
				ui.Text(m.BotsWritePathsEngineHint()).Style(style.FontSize(fsSmall), style.TextColor(hintCol), style.LineHeight(1.4))
			})
		}

		// 2. 只读主机白名单、受信脚本、允许的 MCP 服务与允许的插件（透出后端已有字段）
		roleChipListField(m, "role-host", m.BotsReadOnlyHostsLabel(), m.BotsReadOnlyHostsPlaceholder(), "", &f.readOnlyHosts, &f.newHost, owner.markRolesDirty)
		roleChipListField(m, "role-script", m.BotsTrustedScriptsLabel(), m.BotsTrustedScriptsPlaceholder(), "", &f.trustedScripts, &f.newScript, owner.markRolesDirty)
		roleChipListField(m, "role-mcp", m.BotsAllowedMCPServersLabel(), m.BotsAllowedMCPServersPlaceholder(), "", &f.allowedMCPServers, &f.newMCPServer, owner.markRolesDirty)
		roleChipListField(m, "role-plugin", m.BotsAllowedPluginsLabel(), m.BotsAllowedPluginsPlaceholder(), "", &f.allowedPlugins, &f.newPlugin, owner.markRolesDirty)
	})
}

func roleChipListField(m locales.Messages, key, label, placeholder, emptyHint string, items *[]string, draft *string, onChange ...func()) {
	c := ui.Current()
	p := colors(currentTheme(c))
	notify := func() {
		for _, fn := range onChange {
			if fn != nil {
				fn()
			}
		}
	}
	ui.Column().Style(style.Gap(6)).Children(func() {
		ui.Text(label).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
		if len(*items) > 0 {
			ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
				for i, item := range *items {
					idx := i
					ui.Row().Key(key+"-chip-"+item).Style(style.Padding(2, 4, 2, 8), style.Gap(4), style.Radius(rSmall), style.Background(p.fill), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Tooltip(item).Children(func() {
						ui.Text(item).Style(style.FontSize(fsSmall), style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
						iconButtonSized(iconClose, m.BotsChipRemove(), miniBox(), fsSmall).Style(style.NoShrink(true)).OnClick(func() {
							*items = slices.Delete(*items, idx, idx+1)
							notify()
						})
					})
				}
			})
		} else if emptyHint != "" {
			ui.Text(emptyHint).Style(style.FontSize(fsSmall), style.TextColor(p.faint))
		}
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			draftRev := ui.NewSignal(uint64(0))
			var in *ui.TextInputElement
			ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				in = fieldInput(draft, placeholder)
				in.Element.Key(key + "-input")
			})
			add := func() {
				v := strings.TrimSpace(*draft)
				if v == "" {
					return
				}
				if !slices.Contains(*items, v) {
					*items = append(*items, v)
				}
				*draft = ""
				notify()
			}
			in.OnChange(func() {
				draftRev.Update(func(n uint64) uint64 { return n + 1 })
			})
			in.OnSubmit(func() {
				add()
			})
			pressable(textButton(m.BotsChipAdd())).Disabled(func() bool {
				draftRev.Get()
				return strings.TrimSpace(*draft) == ""
			}).OnClick(func() {
				add()
			})
		})
	})
}
