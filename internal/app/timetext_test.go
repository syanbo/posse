package app

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"

	"posse/locales"
)

// 相对时间按分钟、小时、天分档，英文和中文各看边界。
func TestAgoAndElapsed(t *testing.T) {
	en, zh := locales.In("en"), locales.In("zh-Hans")
	// 留出半分钟余量：测试跑的这一会儿不会跨档
	back := func(d time.Duration) time.Time { return time.Now().Add(-d - 30*time.Second) }
	cases := []struct {
		d                   time.Duration
		ago, elapsed, zhAgo string
	}{
		{-30 * time.Second, "Just now", "Just now", "刚刚"},
		{time.Minute, "1 min ago", "1 min", "1 分钟前"},
		{2 * time.Minute, "2 min ago", "2 min", "2 分钟前"},
		{59 * time.Minute, "59 min ago", "59 min", "59 分钟前"},
		{time.Hour, "1 hr ago", "1 hr", "1 小时前"},
		{47 * time.Hour, "47 hr ago", "47 hr", "47 小时前"},
		{48 * time.Hour, "2 days ago", "2 days", "2 天前"},
		{400 * 24 * time.Hour, "400 days ago", "400 days", "400 天前"},
	}
	for _, tc := range cases {
		at := back(tc.d)
		if got := ago(en, at); got != tc.ago {
			t.Errorf("ago(%v) = %q, want %q", tc.d, got, tc.ago)
		}
		if got := elapsed(en, at); got != tc.elapsed {
			t.Errorf("elapsed(%v) = %q, want %q", tc.d, got, tc.elapsed)
		}
		if got := ago(zh, at); got != tc.zhAgo {
			t.Errorf("zh ago(%v) = %q, want %q", tc.d, got, tc.zhAgo)
		}
	}
	if got := agoInline(en, time.Now()); got != "just now" {
		t.Errorf("agoInline now = %q", got)
	}
	if got := agoInline(en, back(5*time.Minute)); got != "5 min ago" {
		t.Errorf("agoInline 5 min = %q", got)
	}
	if got := elapsed(zh, back(3*time.Hour)); got != "3 小时" {
		t.Errorf("zh elapsed = %q", got)
	}
}

// 日期分组、操作记录的日期标题、提交时间：今天、昨天、今年、跨年。
func TestDayTextsEnglish(t *testing.T) {
	en, zh := locales.In(clockLocale("en", 24)), locales.In(clockLocale("zh-Hans", 24))
	now := time.Now()
	at := func(d time.Time, h, m int) time.Time {
		return time.Date(d.Year(), d.Month(), d.Day(), h, m, 5, 0, time.Local)
	}
	today, yesterday := at(now, 0, 1), at(now.AddDate(0, 0, -1), 23, 59)
	lastYear := time.Date(now.Year()-1, 12, 30, 9, 2, 0, 0, time.Local)

	if got := consoleDay(en, today); got != "Today" {
		t.Errorf("consoleDay today %q", got)
	}
	if got := consoleDay(en, yesterday); got != "Yesterday" {
		t.Errorf("consoleDay yesterday %q", got)
	}
	if got := consoleDay(en, lastYear); got != fmt.Sprintf("Dec 30, %d", now.Year()-1) {
		t.Errorf("consoleDay last year %q", got)
	}
	if got := consoleDay(zh, lastYear); got != fmt.Sprintf("%d年12月30日", now.Year()-1) {
		t.Errorf("zh consoleDay last year %q", got)
	}

	if got := commitTime(en, today); got != "Today 00:01" {
		t.Errorf("commitTime today %q", got)
	}
	if got := commitTime(en, yesterday); got != "Yesterday 23:59" {
		t.Errorf("commitTime yesterday %q", got)
	}
	if got := commitTime(en, lastYear); got != fmt.Sprintf("%d-12-30", now.Year()-1) {
		t.Errorf("commitTime last year %q", got)
	}
	if now.YearDay() > 3 {
		jan1 := time.Date(now.Year(), 1, 1, 9, 2, 0, 0, time.Local)
		if got := commitTime(en, jan1); got != "Jan 1 09:02" {
			t.Errorf("commitTime this year %q", got)
		}
		if got := consoleDay(en, jan1); got != "Jan 1" {
			t.Errorf("consoleDay this year %q", got)
		}
		if got := consoleDay(zh, jan1); got != "1月1日" {
			t.Errorf("zh consoleDay this year %q", got)
		}
	}
	if got := commitStamp(en, time.Date(2026, 10, 14, 17, 17, 5, 0, time.Local)); got != "2026-10-14 17:17:05 Wed" {
		t.Errorf("commitStamp %q", got)
	}

	// 跨年日期在 1 月份距今不足 30 天，不能兼作 Older（>30 天）分组样本，单独构造 45 天前的日期。
	older := now.AddDate(0, 0, -45)
	groups := map[time.Time]string{today: "Today", yesterday: "Yesterday", older: "Older",
		now.AddDate(0, 0, -5): "Previous 7 Days", now.AddDate(0, 0, -20): "Previous 30 Days"}
	for d, want := range groups {
		if got := dayGroupText(en, dayGroup(d)); got != want {
			t.Errorf("dayGroup(%v) = %q, want %q", d, got, want)
		}
	}
	if got := dayGroupText(zh, dayGroup(older)); got != "1 个月前" {
		t.Errorf("zh dayGroup %q", got)
	}
}

// 套餐窗口的重置时间：已过、不到一小时、整小时、小时加分钟、超过一天写日期。
func TestResetText(t *testing.T) {
	en, zh := locales.In(clockLocale("en", 24)), locales.In(clockLocale("zh-Hans", 24))
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.Local)
	ms := func(d time.Duration) int64 { return now.Add(d).UnixMilli() }
	cases := []struct {
		d      time.Duration
		en, zh string
	}{
		{-time.Minute, "Already reset", "已重置"},
		{30 * time.Second, "Resets in 1 min", "1 分钟后重置"},
		{58*time.Minute + 30*time.Second, "Resets in 59 min", "59 分钟后重置"},
		{2 * time.Hour, "Resets in 2 hr", "2 小时后重置"},
		{2*time.Hour + 15*time.Minute, "Resets in 2 hr 15 min", "2 小时 15 分钟后重置"},
		{30*time.Hour + 4*time.Minute, "Resets Oct 23 18:04", "10月23日 18:04 重置"},
	}
	for _, tc := range cases {
		if got := resetText(en, ms(tc.d), now); got != tc.en {
			t.Errorf("resetText(%v) = %q, want %q", tc.d, got, tc.en)
		}
		if got := resetText(zh, ms(tc.d), now); got != tc.zh {
			t.Errorf("zh resetText(%v) = %q, want %q", tc.d, got, tc.zh)
		}
	}
	if resetText(en, 0, now) != "" {
		t.Error("no reset time should be empty")
	}
}

// 日期和时间的中文和原来的 Go 格式一字不差。
func TestDateTextsKeepChinese(t *testing.T) {
	zh := locales.In("zh-Hans")
	for _, at := range []time.Time{time.Date(2026, 1, 2, 9, 4, 5, 0, time.Local), time.Date(2026, 12, 30, 23, 59, 59, 0, time.Local)} {
		if got, want := zh.AppDate(at), at.Format("1月2日"); got != want {
			t.Errorf("AppDate %q, want %q", got, want)
		}
		if got, want := zh.AppDateTime(at), at.Format("1月2日 15:04"); got != want {
			t.Errorf("AppDateTime %q, want %q", got, want)
		}
		if got, want := zh.AppDateTimeSeconds(at), at.Format("1月2日 15:04:05"); got != want {
			t.Errorf("AppDateTimeSeconds %q, want %q", got, want)
		}
	}
}

// 钟点跟系统的时制：12 小时制英文 3:04 PM、中文「下午3:04」，24 小时制和原来一样；四种组合逐个看。
func TestClockHourCycle(t *testing.T) {
	at := time.Date(2026, 10, 14, 15, 4, 5, 0, time.Local)
	cases := []struct {
		lang                     string
		hc                       int
		time, seconds, dt, today string
		digits, stamp, resetAt   string
	}{
		{"en", 24, "15:04", "15:04:05", "Oct 14 15:04", "Today 15:04", "10-14 15:04", "2026-10-14 15:04:05 Wed", "Resets Oct 14 15:04"},
		{"en", 12, "3:04 PM", "3:04:05 PM", "Oct 14 3:04 PM", "Today 3:04 PM", "10-14 3:04 PM", "2026-10-14 3:04:05 PM Wed", "Resets Oct 14 3:04 PM"},
		{"zh-Hans", 24, "15:04", "15:04:05", "10月14日 15:04", "今天 15:04", "10-14 15:04", "2026-10-14 15:04:05 周三", "10月14日 15:04 重置"},
		{"zh-Hans", 12, "下午3:04", "下午3:04:05", "10月14日 下午3:04", "今天 下午3:04", "10-14 下午3:04", "2026-10-14 下午3:04:05 周三", "10月14日 下午3:04 重置"},
	}
	for _, tc := range cases {
		m := locales.In(clockLocale(tc.lang, tc.hc))
		got := []string{m.AppTime(at), m.AppTimeSeconds(at), m.AppDateTime(at), m.AppTodayAt(at),
			m.AppDigitsDateTime(at.Format("01-02"), at), commitStamp(m, at), m.UsageResetAt(at)}
		want := []string{tc.time, tc.seconds, tc.dt, tc.today, tc.digits, tc.stamp, tc.resetAt}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s %dh #%d = %q, want %q", tc.lang, tc.hc, i, got[i], want[i])
			}
		}
	}
	// 没有时制（Tester 的零值 Region）按 24 小时；语言自带的扩展保留，只补时制
	if got := locales.In(clockLocale("en", 0)).AppTime(at); got != "15:04" {
		t.Errorf("hour cycle 0 = %q", got)
	}
	if got := clockLocale("en-u-nu-latn", 12); got != "en-u-nu-latn-hc-h12" {
		t.Errorf("clockLocale with extension = %q", got)
	}

	// 视图里的 L() 跟着窗口的 Region 走
	var shown string
	tt := newTester(func() {
		ui.Effect(func() { shown = L().AppTime(at) })
	}, 200, 100)
	tt.Frame()
	if shown != "15:04" {
		t.Errorf("tester default = %q", shown)
	}
	tt.SetLocale("en")
	tt.SetRegion(i18n.Region{HourCycle: 12})
	tt.Frame()
	if shown != "3:04 PM" {
		t.Errorf("tester 12-hour = %q", shown)
	}
}
