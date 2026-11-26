package schedule

import (
	"fmt"
	"strings"
	"time"
)

// Languages of Text.
const (
	En = "en"
	Ja = "ja"
)

var dayNamesJa = []string{"日", "月", "火", "水", "木", "金", "土"}
var dayNamesEn = []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}

// Text describes a normalized schedule in words, in lang (Ja or En; others
// are taken as En): "毎日 9:00 と 18:00", "every day at 9:00 and 18:00".
func Text(s Spec, lang string) string {
	ja := lang == Ja
	var t string
	switch s.Type {
	case Every:
		d, _ := time.ParseDuration(s.Interval)
		t = everyText(d, ja)
	case Daily:
		t = pick(ja, "毎日 "+times(s.At, ja), "every day at "+times(s.At, ja))
	case Weekdays:
		t = pick(ja, "平日 "+times(s.At, ja), "weekdays at "+times(s.At, ja))
	case Weekly:
		var ds []string
		for _, d := range s.Days {
			ds = append(ds, pick(ja, dayNamesJa[dayIndex(d)], dayNamesEn[dayIndex(d)]))
		}
		t = pick(ja, "毎週 "+strings.Join(ds, "・")+" "+times(s.At, ja),
			"every "+strings.Join(ds, ", ")+" at "+times(s.At, ja))
	case Monthly:
		t = pick(ja, fmt.Sprintf("毎月 %d 日 %s", s.Day, times(s.At, ja)),
			fmt.Sprintf("on day %d of every month at %s", s.Day, times(s.At, ja)))
	case Once:
		at := ""
		if len(s.At) == 1 {
			at = strings.Replace(s.At[0], "T", " ", 1)
		}
		t = pick(ja, at+" に 1 回", "once at "+at)
	default:
		t = "cron " + s.Expr
	}
	if s.Timezone != "" {
		t += " (" + s.Timezone + ")"
	}
	return t
}

func pick(ja bool, j, e string) string {
	if ja {
		return j
	}
	return e
}

func everyText(d time.Duration, ja bool) string {
	m := int(d / time.Minute)
	switch {
	case m == 60:
		return pick(ja, "1 時間ごと", "every hour")
	case m%60 == 0:
		return pick(ja, fmt.Sprintf("%d 時間ごと", m/60), fmt.Sprintf("every %d hours", m/60))
	case m == 1:
		return pick(ja, "1 分ごと", "every minute")
	}
	return pick(ja, fmt.Sprintf("%d 分ごと", m), fmt.Sprintf("every %d minutes", m))
}

// times lists times of day as 9:00, without the leading zero.
func times(at []string, ja bool) string {
	ts := make([]string, len(at))
	for i, a := range at {
		ts[i] = strings.TrimPrefix(a, "0")
		if strings.HasPrefix(ts[i], ":") { // 00:30
			ts[i] = "0" + ts[i]
		}
	}
	switch {
	case len(ts) <= 1:
		return strings.Join(ts, "")
	case ja && len(ts) == 2:
		return ts[0] + " と " + ts[1]
	case ja:
		return strings.Join(ts, "、")
	}
	return strings.Join(ts[:len(ts)-1], ", ") + " and " + ts[len(ts)-1]
}
