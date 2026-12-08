//go:build darwin

package battery

import (
	"context"
	"os/exec"
)

func probeSystem(ctx context.Context) (*Status, bool) {
	out, err := exec.CommandContext(ctx, "/usr/bin/pmset", "-g", "batt").Output()
	if err != nil {
		return nil, false
	}
	return ParsePMSet(string(out))
}
