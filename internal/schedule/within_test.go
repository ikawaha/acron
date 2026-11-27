package schedule

import (
	"strings"
	"testing"
	"time"
)

func TestNormalizeWithin(t *testing.T) {
	for _, c := range []struct {
		in   Spec
		want Spec
		err  string
	}{
		{in: Spec{Type: Within, Within: "60m"}, want: Spec{Type: Within, Within: "1h"}},
		{in: Spec{Type: Within, Within: "1h", MinInterval: "40m", Anchor: "success", RetryAfter: "10m"},
			want: Spec{Type: Within, Within: "1h", MinInterval: "40m", RetryAfter: "10m"}},
		{in: Spec{Type: Within, Within: "2h", Anchor: "start"}, want: Spec{Type: Within, Within: "2h", Anchor: "start"}},
		{in: Spec{Type: Within}, err: "needs within"},
		{in: Spec{Type: Within, Within: "30s"}, err: "whole minutes"},
		{in: Spec{Type: Within, Within: "200h"}, err: "within"},
		{in: Spec{Type: Within, Within: "1h", MinInterval: "2h"}, err: "min_interval"},
		{in: Spec{Type: Within, Within: "1h", RetryAfter: "2h"}, err: "retry_after"},
		{in: Spec{Type: Within, Within: "1h", Anchor: "end"}, err: "anchor"},
		{in: Spec{Type: Within, Within: "1h", Timezone: "Asia/Tokyo"}, err: "timezone"},
		{in: Spec{Type: Within, Within: "1h", At: []string{"09:00"}}, err: "does not take at"},
		{in: Spec{Type: Daily, At: []string{"09:00"}, Within: "1h"}, err: "does not take within"},
	} {
		got, err := Normalize(c.in)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%+v: err = %v, want %q", c.in, err, c.err)
			}
			continue
		}
		if err != nil || !got.Equal(c.want) {
			t.Errorf("%+v: %+v, %v; want %+v", c.in, got, err, c.want)
		}
	}
	if s := MustParse("within 90m"); !s.Equal(Spec{Type: Within, Within: "1h30m"}) {
		t.Errorf("within 90m: %+v", s)
	}
	if n, err := NextN(MustParse("within 1h"), time.Now(), 3); err != nil || len(n) != 0 {
		t.Errorf("NextN: %v, %v", n, err)
	}
}

func TestWithinText(t *testing.T) {
	for _, c := range []struct {
		s      Spec
		ja, en string
	}{
		{MustParse("within 1h"), "成功から 1 時間以内（30 分あける）", "within 1h of the last success (at least 30m apart)"},
		{Spec{Type: Within, Within: "1h30m", MinInterval: "1h", Anchor: AnchorStart},
			"開始から 1 時間 30 分以内（1 時間あける）", "within 1h30m of the last start (at least 1h apart)"},
	} {
		if got := Text(c.s, Ja); got != c.ja {
			t.Errorf("ja: %q, want %q", got, c.ja)
		}
		if got := Text(c.s, En); got != c.en {
			t.Errorf("en: %q, want %q", got, c.en)
		}
	}
}

func TestPlanWithin(t *testing.T) {
	t0 := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	ptr := func(v time.Time) *time.Time { return &v }
	ok := func(start, end int) Result { return Result{Start: at(start), End: at(end), Success: true} }
	fail := func(start, end int) Result { return Result{Start: at(start), End: at(end), Retry: true} }
	denied := func(start, end int) Result { return Result{Start: at(start), End: at(end)} }
	hourly := MustParse("within 1h") // min_interval 30m, retry_after 5m

	for _, c := range []struct {
		name        string
		s           Spec
		results     []Result // the latest first
		lastSuccess *time.Time
		next, due   time.Time
	}{
		{name: "never ran: now", s: hourly, next: time.Time{}, due: at(60)},
		{name: "after a success", s: hourly, results: []Result{ok(0, 10)}, lastSuccess: ptr(at(10)), next: at(40), due: at(70)},
		{name: "a failure before the deadline: retry_after", s: hourly,
			results: []Result{fail(40, 45), ok(0, 10)}, lastSuccess: ptr(at(10)), next: at(50), due: at(70)},
		{name: "failures past the deadline double the wait", s: hourly,
			results: []Result{fail(90, 91), fail(80, 81), fail(70, 71), fail(40, 45), ok(0, 10)}, lastSuccess: ptr(at(10)),
			next: at(91 + 20), due: at(70)},
		{name: "the wait stops at within", s: hourly,
			results:     []Result{fail(200, 201), fail(150, 151), fail(120, 121), fail(100, 101), fail(90, 91), fail(80, 81), fail(70, 71)},
			lastSuccess: ptr(at(10)), next: at(201 + 60), due: at(70)},
		{name: "a failure another run cannot fix waits within", s: hourly,
			results: []Result{denied(40, 45), ok(0, 10)}, lastSuccess: ptr(at(10)), next: at(105), due: at(70)},
		{name: "never succeeded: from the creation", s: hourly,
			results: []Result{fail(0, 1)}, next: at(6), due: at(60)},
		{name: "anchor start: from the last start, success or not", s: Spec{Type: Within, Within: "1h", Anchor: AnchorStart},
			results: []Result{ok(20, 50)}, lastSuccess: ptr(at(50)), next: at(50), due: at(80)},
		{name: "anchor start, after a failure: retry_after", s: Spec{Type: Within, Within: "1h", Anchor: AnchorStart, RetryAfter: "10m"},
			results: []Result{fail(20, 25)}, next: at(35), due: at(80)},
	} {
		plan, err := c.s.PlanWithin(t0, c.results, c.lastSuccess)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !plan.Next.Equal(c.next) || !plan.Deadline.Equal(c.due) {
			t.Errorf("%s: next %s, due %s; want %s, %s", c.name, plan.Next.Format("15:04"), plan.Deadline.Format("15:04"),
				c.next.Format("15:04"), c.due.Format("15:04"))
		}
	}
}
