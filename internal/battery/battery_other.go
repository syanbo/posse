//go:build !darwin && !linux

package battery

import "context"

func probeSystem(context.Context) (*Status, bool) {
	return nil, true
}
