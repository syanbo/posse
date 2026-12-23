package cli

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"posse/internal/store"
)

func cmdSquadList(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("bot squad list", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse bot squad list")
	}
	var out struct {
		Squads []store.Squad `json:"squads"`
	}
	if err := e.call("squad.list", nil, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		if len(out.Squads) == 0 {
			fmt.Fprintln(e.out, "(no squads configured; run `posse bot squad presets` or `posse bot squad save --name <name> --bot <bot>...`)")
			return
		}
		for _, sq := range out.Squads {
			line := fmt.Sprintf("%-14s  %-18s  mode=%-8s  bots=%s", sq.ID, sq.Name, sq.Mode, strings.Join(sq.BotIDs, ","))
			if sq.LeadBotID != "" {
				line += "  lead=" + sq.LeadBotID
			}
			if sq.AutoHandoff {
				line += "  auto-handoff"
			}
			fmt.Fprintln(e.out, line)
		}
	})
}

func cmdSquadPresets(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("bot squad presets", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse bot squad presets")
	}
	var out struct {
		Added  []store.Squad `json:"added"`
		Squads []store.Squad `json:"squads"`
	}
	if err := e.call("squad.presets", nil, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		if len(out.Added) == 0 {
			fmt.Fprintf(e.out, "all preset squads already exist (%d total)\n", len(out.Squads))
			return
		}
		names := make([]string, 0, len(out.Added))
		for _, sq := range out.Added {
			names = append(names, sq.Name)
		}
		fmt.Fprintf(e.out, "added %d preset squad(s): %s\n", len(out.Added), strings.Join(names, ", "))
	})
}

// cmdSquadSave 创建或更新小队模板；传入 --id 时先拉取现有配置按显式旗标合并再整对象写回（并发写入以最后一次为准）。
func cmdSquadSave(e *env, args []string) error {
	fs := flag.NewFlagSet("bot squad save", flag.ContinueOnError)
	id := fs.String("id", "", "existing squad ID to update")
	name := fs.String("name", "", "squad display name")
	desc := fs.String("desc", "", "squad description")
	mode := fs.String("mode", "", "squad mode (free|pipeline|parallel)")
	var bots multiFlag
	fs.Var(&bots, "bot", "bot ID or name (repeatable)")
	lead := fs.String("lead", "", "lead bot ID or name")
	autoHandoff := fs.Bool("auto-handoff", false, "automatically hand off in pipeline mode")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse bot squad save [--id ID] --name N [--desc D] [--mode free|pipeline|parallel] --bot B... [--lead B] [--auto-handoff]")
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	params := map[string]any{
		"caller": os.Getenv("POSSE_TERMINAL_ID"),
	}
	if curID := strings.TrimSpace(*id); curID != "" {
		var listed struct {
			Squads []store.Squad `json:"squads"`
		}
		if err := e.call("squad.list", nil, &listed); err != nil {
			return err
		}
		var cur store.Squad
		found := false
		for _, sq := range listed.Squads {
			if sq.ID == curID || strings.EqualFold(sq.Name, curID) {
				cur = sq
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("squad %q not found", curID)
		}
		if set["name"] {
			cur.Name = *name
		}
		if set["desc"] {
			cur.Description = *desc
		}
		if set["mode"] {
			cur.Mode = *mode
		}
		if set["bot"] {
			cur.BotIDs = []string(bots)
		}
		if set["lead"] {
			cur.LeadBotID = *lead
		}
		if set["auto-handoff"] {
			cur.AutoHandoff = *autoHandoff
		}
		params["id"] = cur.ID
		params["name"] = cur.Name
		params["description"] = cur.Description
		params["mode"] = cur.Mode
		params["roleIds"] = cur.BotIDs
		params["leadRoleId"] = cur.LeadBotID
		params["autoHandoff"] = cur.AutoHandoff
	} else {
		if strings.TrimSpace(*name) == "" || len(bots) == 0 {
			return fmt.Errorf("usage: posse bot squad save [--id ID] --name N [--desc D] [--mode free|pipeline|parallel] --bot B... [--lead B] [--auto-handoff]")
		}
		params["name"] = *name
		params["description"] = *desc
		params["mode"] = *mode
		params["roleIds"] = []string(bots)
		params["leadRoleId"] = *lead
		params["autoHandoff"] = *autoHandoff
	}

	var saved store.Squad
	if err := e.call("squad.save", params, &saved); err != nil {
		return err
	}
	return e.emit(saved, func() {
		fmt.Fprintf(e.out, "saved squad %s (%s)\n", saved.ID, saved.Name)
	})
}

func cmdSquadRm(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("bot squad rm", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "bot squad rm"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse bot squad rm <squad>")
	}
	var out struct {
		Deleted string `json:"deleted"`
	}
	if err := e.call("squad.delete", map[string]string{
		"squad":  pos[0],
		"caller": os.Getenv("POSSE_TERMINAL_ID"),
	}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "deleted squad %s\n", out.Deleted)
	})
}

func cmdSquadLaunch(e *env, args []string) error {
	fs := flag.NewFlagSet("bot squad launch", flag.ContinueOnError)
	ws := fs.String("workspace", "", "workspace ID or name")
	title := fs.String("title", "", "optional discussion title")
	isolate := fs.Bool("isolate-worktrees", false, "give each member an isolated worktree")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "bot squad launch"); err != nil {
		return err
	}
	if len(pos) > 1 || strings.TrimSpace(*ws) == "" {
		return fmt.Errorf("usage: posse bot squad launch <squad> --workspace W [--title T] [--isolate-worktrees]")
	}
	var out struct {
		Discussion store.Discussion `json:"discussion"`
		Members    []store.Member   `json:"members"`
	}
	if err := e.call("squad.launch", map[string]any{
		"squad":            pos[0],
		"workspace":        strings.TrimSpace(*ws),
		"title":            strings.TrimSpace(*title),
		"isolateWorktrees": *isolate,
		"caller":           caller(),
	}, &out); err != nil {
		return err
	}
	return e.emit(out, func() {
		fmt.Fprintf(e.out, "launched discussion %s (%s) with %d member(s)\n", out.Discussion.Key, out.Discussion.Title, len(out.Members))
	})
}
