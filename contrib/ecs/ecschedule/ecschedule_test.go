package ecschedule

import (
	"strings"
	"testing"
	"time"

	"github.com/ikawaha/acron/internal/schedule"
)

func TestConvertCron(t *testing.T) {
	for in, want := range map[string]Cron{
		"cron(5,25,45 19 * * ? *)": {"5,25,45 19 * * ?", "UTC"},
		"cron(* * * * ? *)":        {"* * * * ?", "UTC"},
		"cron(*/10 1-9 ? * 2-6 *)": {"*/10 1-9 ? * 1-5", "UTC"}, // MON-FRI
		"cron(15 21-13 * * ? *)":   {"15 21-23,0-13 * * ?", "UTC"},
		"cron(0 9 ? * 1,7 *)":      {"0 9 ? * 0,6", "UTC"}, // SUN, SAT
		"cron(0 9 ? * MON-FRI *)":  {"0 9 ? * MON-FRI", "UTC"},
		"cron(0 0 1 * ? *)":        {"0 0 1 * ?", "UTC"},
		"cron(45 16 L * ? *)":      {"45 1 1 * *", "Asia/Tokyo"},
		"cron(10,40 19 L * ? *)":   {"10,40 4 1 * *", "Asia/Tokyo"},
		" cron(3,33 8 3 * ? *) ":   {"3,33 8 3 * ?", "UTC"},
		"cron(0 6-2 * * ? *)":      {"0 6-23,0-2 * * ?", "UTC"},
		"cron(0/15 * * * ? *)":     {"0/15 * * * ?", "UTC"},
		"cron(0 12 ? * 6-2 *)":     {"0 12 ? * 5-6,0-1", "UTC"}, // FRI-MON past SAT
		"cron(30 23-11 * * ? *)":   {"30 23,0-11 * * ?", "UTC"}, // 23 alone, not 23-23
		"cron(0 22-0 * * ? *)":     {"0 22-23,0 * * ?", "UTC"},  // 0 alone, not 0-0
		"cron(0 9 ? * 7-1 *)":      {"0 9 ? * 6,0", "UTC"},      // SAT-SUN
	} {
		got, err := ConvertCron(in)
		if err != nil || got != want {
			t.Errorf("ConvertCron(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{"rate(5 minutes)", "cron(0 0 * * ? 2027)", "cron(0 10 L * ? *)", "cron(0 9 ? * 6L *)", "cron(0 9 ? * 2#1 *)", "cron(0 9 15W * ? *)", "cron(0 0 * *)", "cron(0 22-2/2 * * ? *)"} {
		if got, err := ConvertCron(in); err == nil {
			t.Errorf("ConvertCron(%q) = %+v, want an error", in, got)
		}
	}
}

// The converted crons start at the times EventBridge does: the times of a
// small evaluator of AWS cron (UTC, days of the week 1-7, ranges past the
// end, L) against those of acron, minute by minute.
func TestConvertCronTimes(t *testing.T) {
	for _, in := range []string{"cron(*/10 1-9 ? * 2-6 *)", "cron(15 21-13 * * ? *)", "cron(0 12 ? * 6-2 *)", "cron(45 16 L * ? *)", "cron(25 18 L * ? *)"} {
		c, err := ConvertCron(in)
		if err != nil {
			t.Fatal(err)
		}
		spec, err := schedule.Normalize(schedule.Spec{Type: schedule.Cron, Expr: c.Expr, Timezone: c.Timezone})
		if err != nil {
			t.Fatal(err)
		}
		start := time.Date(2027, 1, 25, 0, 0, 0, 0, time.UTC)
		end := start.AddDate(0, 2, 0) // the ends of January and February
		var want, got []time.Time
		for x := start; x.Before(end); x = x.Add(time.Minute) {
			if awsMatch(t, in, x) {
				want = append(want, x)
			}
		}
		for x := start.Add(-time.Second); ; {
			n, _ := schedule.Next(spec, x)
			if n == nil || !n.Before(end) {
				break
			}
			got = append(got, n.UTC())
			x = *n
		}
		if len(got) != len(want) || len(want) == 0 {
			t.Fatalf("%s: %d runs, want %d", in, len(got), len(want))
		}
		for i := range got {
			if !got[i].Equal(want[i]) {
				t.Fatalf("%s: run %d at %s, want %s", in, i, got[i], want[i])
			}
		}
	}
}

// awsMatch tells whether EventBridge starts expr at t, for the forms of the
// test: numbers, lists, ranges (past the end too), */n, ? and L.
func awsMatch(t *testing.T, expr string, x time.Time) bool {
	f := strings.Fields(strings.TrimSuffix(strings.TrimPrefix(expr, "cron("), ")"))
	in := func(field string, v, min, max int) bool {
		if field == "*" || field == "?" {
			return true
		}
		for _, p := range strings.Split(field, ",") {
			if s, ok := strings.CutPrefix(p, "*/"); ok {
				n := atoi(t, s)
				if (v-min)%n == 0 {
					return true
				}
				continue
			}
			a, b, isRange := strings.Cut(p, "-")
			lo, hi := atoi(t, a), atoi(t, a)
			if isRange {
				hi = atoi(t, b)
			}
			if lo <= hi && v >= lo && v <= hi || lo > hi && (v >= lo || v <= hi) {
				return true
			}
		}
		return false
	}
	dom := f[2] == "L" && x.AddDate(0, 0, 1).Day() == 1 || f[2] != "L" && in(f[2], x.Day(), 1, 31)
	return in(f[0], x.Minute(), 0, 59) && in(f[1], x.Hour(), 0, 23) && dom && in(f[3], int(x.Month()), 1, 12) && in(f[4], int(x.Weekday())+1, 1, 7)
}

func atoi(t *testing.T, s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			t.Fatalf("not a number: %q", s)
		}
		n = n*10 + int(r-'0')
	}
	return n
}

const sample = `region: ap-northeast-1
cluster: example-production
role: ecs-events
rules:
- name: nightly-report-1
  description: send the daily report
  scheduleExpression: cron(5,25,45 19 * * ? *)
  taskDefinition: example-batch
  launch_type: FARGATE
  network_configuration:
    aws_vpc_configuration:
      subnets:
      - {{ must_env "SUBNET_1" }}
      - {{ must_env "SUBNET_2" }}
      security_groups:
      - {{ must_env "SECURITY_GROUP" }}
  containerOverrides:
  - name: app
    command: ['/usr/local/bin/report', '--daily', "it's a test"]
    environment:
      RULE: nightly-report-1
      MODE: '{{ env "MODE" "fast" }}'
- name: month-end
  scheduleExpression: cron(45 16 L * ? *)
  taskDefinition: example-batch
  disabled: true
- name: Every_Five
  scheduleExpression: rate(5 minutes)
  taskDefinition: example-batch
`

func TestParseAndJob(t *testing.T) {
	c, vars, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(vars, ",") != "MODE,SECURITY_GROUP,SUBNET_1,SUBNET_2" {
		t.Errorf("vars = %v", vars)
	}
	if c.Cluster != "example-production" || len(c.Rules) != 3 || !c.Rules[1].Disabled {
		t.Fatalf("config = %+v", c)
	}
	name, file, err := Job(c, c.Rules[0], Options{Timeout: "3h", Tags: []string{"ecs"}})
	if err != nil {
		t.Fatal(err)
	}
	want := `description: 'send the daily report (ECS: cron(5,25,45 19 * * ? *))'
kind: command
tags: [ecs]
workdir: /
command: acron-ecs run --rule nightly-report-1 --region ap-northeast-1 --cluster example-production --task-definition example-batch --launch-type FARGATE --subnet "${SUBNET_1}" --subnet "${SUBNET_2}" --security-group "${SECURITY_GROUP}" --env MODE="${MODE:-fast}" --env RULE=nightly-report-1 --container app -- /usr/local/bin/report --daily 'it'\''s a test'
schedule: {type: cron, expr: '5,25,45 19 * * ?', timezone: UTC}
timeout: 3h
stop_grace: 1m
`
	if name != "nightly-report-1" || string(file) != want {
		t.Errorf("job %s:\n%s\nwant:\n%s", name, file, want)
	}
	name, file, err = Job(c, c.Rules[1], Options{})
	if err != nil || name != "month-end" || !strings.Contains(string(file), "schedule: {type: cron, expr: 45 1 1 * *, timezone: Asia/Tokyo}") {
		t.Errorf("month end: %s %v\n%s", name, err, file)
	}
	if _, _, err := Job(c, c.Rules[2], Options{}); err == nil {
		t.Error("a rate(...) rule converted")
	}
	if _, _, err := Parse([]byte("rules:\n- name: x\n  scheduleExpression: '{{ file \"x\" }}'\n")); err == nil {
		t.Error("another template taken")
	}
}

func TestQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/usr/local/bin/x": "/usr/local/bin/x",
		"a b":              "'a b'",
		"it's":             `'it'\''s'`,
		"${X}":             `"${X}"`,
		"pre-${X}-post":    `pre-"${X}"-post`,
		"":                 "''",
		"$(rm -rf /)":      `'$(rm -rf /)'`,
		"K=${X:-a b}":      `K="${X:-a b}"`,
	} {
		if got := quote(in); got != want {
			t.Errorf("quote(%q) = %s, want %s", in, got, want)
		}
	}
}
