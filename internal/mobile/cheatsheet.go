package mobile

import (
	"context"
	"encoding/json"
	"time"

	"posse/internal/agent"
	"posse/internal/cheatsheet"
)

// CheatsheetProvider 是可选接口，供常驻进程向手机暴露指定终端当前工作区的可用技能与 agent 版本。
type CheatsheetProvider interface {
	TerminalCheatsheet(ctx context.Context, terminalID, agentName string) (cheatsheet.TerminalInfo, error)
}

type quickCommandItem struct {
	Name    string `json:"name"`
	Args    string `json:"args,omitempty"`
	Desc    string `json:"desc"`
	Insert  string `json:"insert"`
	Warn    bool   `json:"warn,omitempty"`
	Builtin bool   `json:"builtin,omitempty"`
}

// cheatsheetMethod 处理 terminal.cheatsheet（声明 posse.cheatsheet.v1 的连接可用）：
// 返回当前 agent 的平铺命令列表与技能列表（内置技能 + 当前终端工作区实时扫描技能）。
func (c *conn) cheatsheetMethod(req request, p json.RawMessage) bool {
	if req.Method != "terminal.cheatsheet" {
		return false
	}
	if !c.hasCapability("posse.cheatsheet.v1") {
		c.failHigh(req.ID, "method_not_found", "Unknown method: "+req.Method)
		return true
	}
	var a struct {
		Terminal string `json:"terminal"`
		Agent    string `json:"agent"`
	}
	if len(p) > 0 {
		if err := json.Unmarshal(p, &a); err != nil {
			c.failHigh(req.ID, "invalid_params", err.Error())
			return true
		}
	}
	name := agent.NormalizeName(a.Agent)
	if name == "" {
		c.failHigh(req.ID, "invalid_params", "agent is required")
		return true
	}
	sheet, ok := cheatsheet.For(name, string(c.language()))
	if !ok {
		c.failHigh(req.ID, "unsupported", "unsupported agent: "+name)
		return true
	}
	c.async(req.ID, func() error {
		var scanned []cheatsheet.Skill
		if a.Terminal != "" {
			if cp, ok := c.srv.host.(CheatsheetProvider); ok {
				ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
				info, err := cp.TerminalCheatsheet(ctx, a.Terminal, name)
				cancel()
				if err == nil {
					scanned = info.Skills
				}
			}
		}
		if c.ctx.Err() != nil {
			return nil
		}

		commands := make([]quickCommandItem, 0, 48)
		skillsList := make([]quickCommandItem, 0, len(scanned)+16)
		seenSkill := map[string]bool{}

		appendScanned := func(builtin bool) {
			for _, sk := range scanned {
				if sk.Builtin != builtin {
					continue
				}
				full := sheet.SkillPrefix + sk.Name
				if seenSkill[full] {
					continue
				}
				seenSkill[full] = true
				skillsList = append(skillsList, quickCommandItem{
					Name:    full,
					Desc:    sk.Description,
					Insert:  full + " ",
					Builtin: sk.Builtin,
				})
			}
		}
		// 工作区/用户技能排在系统内置技能前面，方便直接调用。
		appendScanned(false)
		appendScanned(true)

		for _, sec := range sheet.Sections {
			switch sec.Kind {
			case cheatsheet.KindCommand:
				for _, it := range sec.Items {
					commands = append(commands, quickCommandItem{
						Name:   it.Name,
						Args:   it.Args,
						Desc:   it.Desc,
						Insert: cheatsheet.Insert(cheatsheet.KindCommand, it),
						Warn:   it.Warn,
					})
				}
			case cheatsheet.KindSkill:
				for _, it := range sec.Items {
					if seenSkill[it.Name] {
						continue
					}
					seenSkill[it.Name] = true
					skillsList = append(skillsList, quickCommandItem{
						Name:    it.Name,
						Args:    it.Args,
						Desc:    it.Desc,
						Insert:  cheatsheet.Insert(cheatsheet.KindSkill, it),
						Warn:    it.Warn,
						Builtin: true,
					})
				}
			}
		}

		return c.reply(req.ID, map[string]any{
			"agent":       name,
			"skillPrefix": sheet.SkillPrefix,
			"commands":    commands,
			"skills":      skillsList,
		})
	})
	return true
}
