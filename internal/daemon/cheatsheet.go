package daemon

import (
	"context"
	"encoding/json"
	"slices"

	"posse/internal/agent"
	"posse/internal/cheatsheet"
	"posse/internal/rpc"
	"posse/internal/skills"
)

func (d *Daemon) terminalCheatsheet(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Terminal  string `json:"terminal"`
		Agent     string `json:"agent"`
		AutoAgent bool   `json:"autoAgent"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	return d.terminalCheatsheetInfoWithAuto(ctx, p.Terminal, p.Agent, p.AutoAgent)
}

func (d *Daemon) terminalCheatsheetInfo(ctx context.Context, terminalID, agentName string) (cheatsheet.TerminalInfo, error) {
	return d.terminalCheatsheetInfoWithAuto(ctx, terminalID, agentName, false)
}

func (d *Daemon) terminalCheatsheetInfoWithAuto(ctx context.Context, terminalID, agentName string, autoAgent bool) (cheatsheet.TerminalInfo, error) {
	s := d.liveSession(terminalID)
	if s == nil || !s.Running() {
		return cheatsheet.TerminalInfo{}, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", terminalID)
	}
	w, err := d.store.Workspace(s.WorkspaceID)
	if err != nil {
		return cheatsheet.TerminalInfo{}, err
	}
	s.mu.Lock()
	name, dir, extra := s.agent, s.agyDir, s.agyDirs
	s.mu.Unlock()
	cur := agent.NormalizeName(name)
	want := agent.NormalizeName(agentName)
	if autoAgent && want == "" {
		if cur == "" {
			return cheatsheet.TerminalInfo{}, rpc.Errorf(rpc.CodeBadRequest, "terminal %s is not running an agent", terminalID)
		}
	} else if cur == "" || want == "" || cur != want {
		return cheatsheet.TerminalInfo{}, rpc.Errorf(rpc.CodeConflict, "terminal agent changed")
	}
	list := cheatsheet.AvailableSkills(skills.Options{Home: d.agentDataHome(), Dir: w.Path, AntigravityDir: dir, AntigravityDirs: extra}, cur)
	if err := ctx.Err(); err != nil {
		return cheatsheet.TerminalInfo{}, err
	}
	s.mu.Lock()
	changed := agent.NormalizeName(s.agent) != cur || s.agyDir != dir || !slices.Equal(s.agyDirs, extra)
	s.mu.Unlock()
	if changed || !s.Running() {
		return cheatsheet.TerminalInfo{}, rpc.Errorf(rpc.CodeConflict, "terminal agent changed")
	}
	return cheatsheet.TerminalInfo{
		Version: cheatsheet.RunningPathVersion(s.Pid(), cur),
		Skills:  list,
	}, nil
}
