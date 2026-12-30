package cli

import (
	"strings"
	"testing"
)

func TestRetiredDiscussionCommandsRemoved(t *testing.T) {
	retired := []string{
		"discussion create",
		"discussion add-member",
		"discussion remove-member",
		"discussion mention",
	}
	for _, name := range retired {
		if cmd, _ := lookup(strings.Fields(name)); cmd != nil && cmd.name == name {
			t.Errorf("retired command still registered: %s", name)
		}
	}

	active := []string{
		"discussion list",
		"discussion show",
		"discussion update",
		"discussion update-member",
		"discussion restart",
		"discussion post",
		"discussion wait",
		"discussion answer",
		"discussion read",
		"discussion pending",
		"discussion summarize",
		"discussion summary",
		"discussion search",
		"discussion key",
		"discussion cancel",
		"discussion stop",
		"discussion interrupt",
		"discussion reorder",
		"discussion trace",
		"discussion retry",
		"discussion confirm",
		"discussion isolate",
		"discussion archive",
		"discussion restore",
	}
	for _, name := range active {
		cmd, rest := lookup(strings.Fields(name))
		if cmd == nil || cmd.name != name || len(rest) != 0 {
			t.Errorf("expected active command %q to remain registered, got cmd=%v rest=%v", name, cmd, rest)
		}
	}
}
