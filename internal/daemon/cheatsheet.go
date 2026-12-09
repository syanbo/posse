package daemon

import (
	"context"
	"encoding/json"
	"slices"

	"posse/internal/cheatsheet"
	"posse/internal/rpc"
	"posse/internal/skills"
)

func (d *Daemon) terminalCheatsheet(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Terminal string `json:"terminal"`
		Agent    string `json:"agent"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	return d.terminalCheatsheetInfo(ctx, p.Terminal, p.Agent)
}

func (d *Daemon) terminalCheatsheetInfo(ctx context.Context, terminalID, agentName string) (cheatsheet.TerminalInfo, error) {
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
	if name == "" || name != agentName {
		return cheatsheet.TerminalInfo{}, rpc.Errorf(rpc.CodeConflict, "terminal agent changed")
	}
	list := cheatsheet.AvailableSkills(skills.Options{Home: d.agentDataHome(), Dir: w.Path, AntigravityDir: dir, AntigravityDirs: extra}, name)
	if err := ctx.Err(); err != nil {
		return cheatsheet.TerminalInfo{}, err
	}
	s.mu.Lock()
	changed := s.agent != name || s.agyDir != dir || !slices.Equal(s.agyDirs, extra)
	s.mu.Unlock()
	if changed || !s.Running() {
		return cheatsheet.TerminalInfo{}, rpc.Errorf(rpc.CodeConflict, "terminal agent changed")
	}
	return cheatsheet.TerminalInfo{
		Version: cheatsheet.RunningPathVersion(s.Pid(), name),
		Skills:  list,
	}, nil
}
