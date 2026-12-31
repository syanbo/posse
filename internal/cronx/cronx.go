// Package cronx 提供零依赖的标准 5 段 Cron 表达式与 IANA 时区调度计算。
package cronx

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule 表示已解析的标准 5 段 Cron（分、时、日、月、周）位图。
type Schedule struct {
	minute uint64 // bits 0..59
	hour   uint32 // bits 0..23
	dom    uint32 // bits 1..31
	month  uint16 // bits 1..12
	dow    uint8  // bits 0..6 (0=Sunday)
	domAny bool
	dowAny bool
}

// NormalizePreset 把常用预设名展开为标准 5 段 Cron，其余原样去除首尾空白返回。
func NormalizePreset(expr string) string {
	s := strings.TrimSpace(expr)
	switch strings.ToLower(s) {
	case "hourly", "@hourly":
		return "0 * * * *"
	case "daily", "@daily":
		return "0 9 * * *"
	case "weekdays", "@weekdays":
		return "0 9 * * 1-5"
	case "weekly", "@weekly":
		return "0 9 * * 1"
	default:
		return s
	}
}

// Parse 解析标准 5 段 Cron（或内置预设名）。支持 *、*/n、a、a-b、a-b/n 和逗号列表；星期支持 0/7=周日。
func Parse(expr string) (Schedule, error) {
	norm := NormalizePreset(expr)
	fields := strings.Fields(norm)
	if len(fields) != 5 {
		return Schedule{}, fmt.Errorf("cron expression must have 5 fields")
	}
	minBits, _, err := parseField(fields[0], 0, 59, false)
	if err != nil {
		return Schedule{}, fmt.Errorf("invalid cron minute: %w", err)
	}
	hourBits, _, err := parseField(fields[1], 0, 23, false)
	if err != nil {
		return Schedule{}, fmt.Errorf("invalid cron hour: %w", err)
	}
	domBits, domAny, err := parseField(fields[2], 1, 31, false)
	if err != nil {
		return Schedule{}, fmt.Errorf("invalid cron day-of-month: %w", err)
	}
	monthBits, _, err := parseField(fields[3], 1, 12, false)
	if err != nil {
		return Schedule{}, fmt.Errorf("invalid cron month: %w", err)
	}
	dowBits, dowAny, err := parseField(fields[4], 0, 7, true)
	if err != nil {
		return Schedule{}, fmt.Errorf("invalid cron day-of-week: %w", err)
	}
	// 标准 cron 中 7 也表示周日（0）
	if dowBits&(1<<7) != 0 {
		dowBits |= 1 << 0
		dowBits &^= 1 << 7
	}
	return Schedule{
		minute: minBits,
		hour:   uint32(hourBits),
		dom:    uint32(domBits),
		month:  uint16(monthBits),
		dow:    uint8(dowBits),
		domAny: domAny,
		dowAny: dowAny,
	}, nil
}

// LoadLocation 解析 IANA 时区，空串回退到本机时区。
func LoadLocation(tz string) (*time.Location, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return time.Local, nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("invalid timezone %q", tz)
	}
	return loc, nil
}

// Validate 校验 Cron 表达式与 IANA 时区。
func Validate(expr, tz string) (Schedule, *time.Location, error) {
	s, err := Parse(expr)
	if err != nil {
		return Schedule{}, nil, err
	}
	loc, err := LoadLocation(tz)
	if err != nil {
		return Schedule{}, nil, err
	}
	return s, loc, nil
}

func (s Schedule) matchDay(t time.Time) bool {
	domMatch := s.dom&(1<<uint(t.Day())) != 0
	dowMatch := s.dow&(1<<uint(t.Weekday())) != 0
	// POSIX cron 约定：dom 与 dow 均非 * 时取并集，否则取交集
	if !s.domAny && !s.dowAny {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

// advanceStrict 保证跳跃后的候选绝对时刻严格晚于 cur；在半小时/45 分钟偏移时区或午夜 DST 跳变下绝不倒退或卡死。
func advanceStrict(cur, cand time.Time) time.Time {
	if cand.After(cur) {
		return cand
	}
	return cur.Add(time.Minute)
}

// Next 返回严格晚于 after 的下一次命中时刻（精确到整分）；超过 8 年（覆盖非闰世纪 2 月 29 日）无匹配返回零值。
func (s Schedule) Next(after time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.Local
	}
	// 用绝对时间对齐到下一个整分钟，避免 Truncate 按 UTC 截断在非整点偏移时区产生偏移
	t := after.In(loc)
	t = t.Add(time.Minute - time.Duration(t.Second())*time.Second - time.Duration(t.Nanosecond()))
	if !t.After(after) {
		t = t.Add(time.Minute)
	}
	limit := t.AddDate(8, 0, 0)
	for !t.After(limit) {
		if s.month&(1<<uint(t.Month())) == 0 {
			cand := time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			t = advanceStrict(t, cand)
			continue
		}
		if !s.matchDay(t) {
			cand := time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			t = advanceStrict(t, cand)
			continue
		}
		if s.hour&(1<<uint(t.Hour())) == 0 {
			// 在当前本地日期上构造下一整点，绝不用 UTC Truncate(time.Hour)（会破坏 Asia/Kolkata 等 +05:30 时区）
			cand := time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc)
			t = advanceStrict(t, cand)
			continue
		}
		if s.minute&(1<<uint(t.Minute())) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}

// RangeSummary 扫描 [from, to] 闭区间内的所有命中时刻（不截断在 256 个），
// 以 O(1) 内存返回命中总数、最后一次命中 last，以及倒数第二次命中 prev（count>=2 时有效）。
// 为防止异常超大时间跨度阻塞调度器，最多扫描 1,000,000 个命中槽（覆盖近 2 年每分钟触发）。
func (s Schedule) RangeSummary(from, to time.Time, loc *time.Location) (count int, last, prev time.Time, capped bool) {
	if loc == nil {
		loc = time.Local
	}
	if from.After(to) {
		return 0, time.Time{}, time.Time{}, false
	}
	const maxScan = 1_000_000
	start := from.In(loc).Add(-time.Minute)
	cur := s.Next(start, loc)
	for !cur.IsZero() && !cur.After(to) {
		if !cur.Before(from) {
			prev = last
			last = cur
			count++
			if count >= maxScan {
				return count, last, prev, true
			}
		}
		cur = s.Next(cur, loc)
	}
	return count, last, prev, false
}

// Between 返回 [from, to] 闭区间内的所有命中时刻，最多返回 limit 个（limit<=0 时默认 256）。
func (s Schedule) Between(from, to time.Time, loc *time.Location, limit int) []time.Time {
	if loc == nil {
		loc = time.Local
	}
	if limit <= 0 {
		limit = 256
	}
	if from.After(to) {
		return nil
	}
	var out []time.Time
	// 从 from 前 1 分钟开始搜索，确保 from 所在分钟命中时也会返回
	start := from.In(loc).Add(-time.Minute)
	cur := s.Next(start, loc)
	for !cur.IsZero() && !cur.After(to) && len(out) < limit {
		if !cur.Before(from) {
			out = append(out, cur)
		}
		cur = s.Next(cur, loc)
	}
	return out
}

func parseField(field string, minVal, maxVal int, isDow bool) (uint64, bool, error) {
	if field == "" {
		return 0, false, fmt.Errorf("empty field")
	}
	// 与 Vixie cron 对齐：单段 * 或 */step 均视为通配起点，使 dom 与 dow 组合按交集而非并集判定。
	any := field == "*" || (strings.HasPrefix(field, "*/") && !strings.ContainsRune(field, ','))
	var bits uint64
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return 0, false, fmt.Errorf("empty list item")
		}
		step := 1
		rangePart := part
		if i := strings.IndexByte(part, '/'); i >= 0 {
			rangePart = part[:i]
			n, err := strconv.Atoi(part[i+1:])
			if err != nil || n <= 0 {
				return 0, false, fmt.Errorf("invalid step in %q", part)
			}
			step = n
		}
		var lo, hi int
		switch {
		case rangePart == "*":
			lo, hi = minVal, maxVal
			if isDow {
				hi = 6
			}
		case strings.ContainsRune(rangePart, '-'):
			ab := strings.SplitN(rangePart, "-", 2)
			a, err1 := strconv.Atoi(ab[0])
			b, err2 := strconv.Atoi(ab[1])
			if err1 != nil || err2 != nil || a < minVal || b > maxVal || a > b {
				return 0, false, fmt.Errorf("invalid range %q", part)
			}
			lo, hi = a, b
		default:
			v, err := strconv.Atoi(rangePart)
			if err != nil || v < minVal || v > maxVal {
				return 0, false, fmt.Errorf("value out of bounds in %q", part)
			}
			// 星期字段中 7 等价于周日 0；先归一再计算带步长范围，避免 7/step 出现 lo=7 > hi=6。
			if isDow && v == 7 {
				v = 0
			}
			lo = v
			if strings.ContainsRune(part, '/') {
				hi = maxVal
				if isDow {
					hi = 6
				}
			} else {
				hi = v
			}
		}
		for v := lo; v <= hi; {
			bits |= 1 << uint(v)
			if v > hi-step {
				break
			}
			v += step
		}
	}
	if bits == 0 {
		return 0, false, fmt.Errorf("empty schedule field")
	}
	return bits, any, nil
}
