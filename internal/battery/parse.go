package battery

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ParsePMSet 解析 macOS `pmset -g batt` 输出。
// 返回值 ok 为 true 表示输出可识别（无内置电池的台式机返回 nil, true）；
// ok 为 false 表示输出为空或无法识别。
func ParsePMSet(out string) (*Status, bool) {
	lines := strings.Split(out, "\n")
	hasHeader := false
	headerPlugged := false

	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		if strings.Contains(lower, "drawing from") {
			hasHeader = true
			if strings.Contains(lower, "'ac power'") {
				headerPlugged = true
			} else if strings.Contains(lower, "'battery power'") {
				headerPlugged = false
			}
			continue
		}
		if !strings.Contains(line, "InternalBattery") {
			continue
		}
		if strings.Contains(lower, "present: false") {
			continue
		}
		pct, rest, ok := extractPercent(line)
		if !ok {
			continue
		}
		plugged := headerPlugged
		charging := false
		for _, part := range strings.Split(rest, ";") {
			tok := strings.TrimSpace(strings.ToLower(part))
			if idx := strings.Index(tok, "present:"); idx >= 0 {
				tok = strings.TrimSpace(tok[:idx])
			}
			switch {
			case tok == "charging" || strings.HasPrefix(tok, "finishing charge"):
				plugged = true
				charging = true
			case tok == "charged" || tok == "ac attached":
				plugged = true
				charging = false
			case tok == "discharging":
				plugged = false
				charging = false
			case strings.HasPrefix(tok, "not charging"):
				charging = false
			}
		}
		return &Status{
			Percent:  clampPercent(pct),
			Plugged:  plugged,
			Charging: charging,
		}, true
	}

	if hasHeader {
		return nil, true
	}
	return nil, false
}

func extractPercent(line string) (int, string, bool) {
	idx := strings.IndexByte(line, '%')
	if idx <= 0 {
		return 0, "", false
	}
	start := idx - 1
	for start >= 0 && line[start] >= '0' && line[start] <= '9' {
		start--
	}
	start++
	if start >= idx {
		return 0, "", false
	}
	n, err := strconv.Atoi(line[start:idx])
	if err != nil {
		return 0, "", false
	}
	rest := line[idx+1:]
	if strings.HasPrefix(rest, ";") {
		rest = rest[1:]
	}
	return n, rest, true
}

// ReadSysPowerSupply 解析 Linux `/sys/class/power_supply` 目录。
// 跳过外设电池（scope=Device），仅汇总系统内置电池；无电池主机返回 nil, true。
func ReadSysPowerSupply(root string) (*Status, bool) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, true
		}
		return nil, false
	}

	mainsOnline := false
	type batReading struct {
		percent     int
		charging    bool
		discharging bool
		plugged     bool
	}
	var bats []batReading

	for _, entry := range entries {
		dir := filepath.Join(root, entry.Name())
		kind := readTrimmed(filepath.Join(dir, "type"))
		switch kind {
		case "Mains", "USB", "USB_PD", "USB_C", "USB_DCP", "USB_CDP", "USB_ACA":
			scope := readTrimmed(filepath.Join(dir, "scope"))
			if scope != "" && !strings.EqualFold(scope, "System") {
				continue
			}
			if readTrimmed(filepath.Join(dir, "online")) == "1" {
				mainsOnline = true
			}
		case "Battery":
			scope := readTrimmed(filepath.Join(dir, "scope"))
			if scope != "" && !strings.EqualFold(scope, "System") {
				continue
			}
			if readTrimmed(filepath.Join(dir, "present")) == "0" {
				continue
			}
			pct, ok := readLinuxCapacity(dir)
			if !ok {
				continue
			}
			st := strings.ToLower(readTrimmed(filepath.Join(dir, "status")))
			r := batReading{percent: clampPercent(pct)}
			switch st {
			case "charging":
				r.charging = true
				r.plugged = true
			case "full", "not charging":
				r.plugged = true
			case "discharging":
				r.discharging = true
			}
			bats = append(bats, r)
		}
	}

	if len(bats) == 0 {
		return nil, true
	}

	sum := 0
	charging := false
	anyPlugged := false
	anyDischarging := false
	for _, b := range bats {
		sum += b.percent
		if b.charging {
			charging = true
		}
		if b.plugged {
			anyPlugged = true
		}
		if b.discharging {
			anyDischarging = true
		}
	}
	plugged := mainsOnline || charging || (anyPlugged && !anyDischarging)
	return &Status{
		Percent:  clampPercent((sum + len(bats)/2) / len(bats)),
		Plugged:  plugged,
		Charging: charging,
	}, true
}

func readLinuxCapacity(dir string) (int, bool) {
	if s := readTrimmed(filepath.Join(dir, "capacity")); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			return n, true
		}
	}
	for _, pair := range [][2]string{{"energy_now", "energy_full"}, {"charge_now", "charge_full"}} {
		nowStr := readTrimmed(filepath.Join(dir, pair[0]))
		fullStr := readTrimmed(filepath.Join(dir, pair[1]))
		if nowStr == "" || fullStr == "" {
			continue
		}
		now, err1 := strconv.ParseInt(nowStr, 10, 64)
		full, err2 := strconv.ParseInt(fullStr, 10, 64)
		if err1 == nil && err2 == nil && full > 0 {
			return int((now*100 + full/2) / full), true
		}
	}
	return 0, false
}

func readTrimmed(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func clampPercent(n int) int {
	if n < 0 {
		return 0
	}
	if n > 100 {
		return 100
	}
	return n
}
