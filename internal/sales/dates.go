package sales

import (
	"strconv"
	"strings"
	"time"
)

var weekdayChars = map[string]time.Weekday{"一": time.Monday, "二": time.Tuesday, "三": time.Wednesday, "四": time.Thursday, "五": time.Friday, "六": time.Saturday, "日": time.Sunday, "天": time.Sunday}

// DatePhrases are the relative date phrases scenarios use; ResolveDate understands them.
var DatePhrases = []string{"今天", "明天", "后天", "下周一", "下周二", "下周三", "下周四", "下周五", "这周五", "周五", "月底"}

// ResolveDate turns a relative date phrase into a date, against recordedAt (not processing
// time, PRD §6.2). Weeks start on Monday: 下周二 from Wednesday 2026-11-18 is 2026-11-24.
func ResolveDate(phrase string, recordedAt time.Time) (time.Time, bool) {
	t := recordedAt.In(CST)
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, CST)
	monday := day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
	offset := func(wd time.Weekday) int { return (int(wd) + 6) % 7 } // Monday 0 … Sunday 6
	switch phrase {
	case "今天":
		return day, true
	case "明天":
		return day.AddDate(0, 0, 1), true
	case "后天":
		return day.AddDate(0, 0, 2), true
	case "大后天":
		return day.AddDate(0, 0, 3), true
	case "月底":
		return time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, CST), true
	}
	for _, pre := range []string{"下周", "下礼拜", "下星期"} {
		if rest, ok := strings.CutPrefix(phrase, pre); ok {
			if wd, ok := weekdayChars[rest]; ok {
				return monday.AddDate(0, 0, 7+offset(wd)), true
			}
		}
	}
	for _, pre := range []string{"这周", "本周", "这礼拜"} {
		if rest, ok := strings.CutPrefix(phrase, pre); ok {
			if wd, ok := weekdayChars[rest]; ok {
				return monday.AddDate(0, 0, offset(wd)), true
			}
		}
	}
	for _, pre := range []string{"周", "星期", "礼拜"} {
		if rest, ok := strings.CutPrefix(phrase, pre); ok {
			if wd, ok := weekdayChars[rest]; ok {
				d := monday.AddDate(0, 0, offset(wd))
				if d.Before(day) {
					d = d.AddDate(0, 0, 7) // the coming one
				}
				return d, true
			}
		}
	}
	if n, ok := strings.CutSuffix(phrase, "号"); ok {
		if v, err := strconv.Atoi(n); err == nil && v >= 1 && v <= 31 {
			d := time.Date(t.Year(), t.Month(), v, 0, 0, 0, 0, CST)
			if d.Before(day) {
				d = d.AddDate(0, 1, 0)
			}
			return d, true
		}
	}
	return time.Time{}, false
}

// Day formats a date as YYYY-MM-DD.
func Day(t time.Time) string { return t.In(CST).Format("2006-01-02") }

var weekdayNames = []string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}

// WeekdayName is 周一 … 周日.
func WeekdayName(t time.Time) string { return weekdayNames[t.In(CST).Weekday()] }
