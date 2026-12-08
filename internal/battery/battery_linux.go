//go:build linux

package battery

import "context"

func probeSystem(context.Context) (*Status, bool) {
	return ReadSysPowerSupply("/sys/class/power_supply")
}
