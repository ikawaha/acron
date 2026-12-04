package service

import (
	"fmt"
	"path"
	"runtime"
	"strings"
	"time"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

// Warnings tells what may be wrong with the definition of a job, as the
// warnings of the job do, in lang ("ja" or "en"); with groups, the groups
// by name, also of the groups in which its runs never start.
func Warnings(j *store.Job, groups map[string]*store.Group, lang string) []string {
	w := warningsOf(j, lang)
	if groups != nil {
		w = append(w, groupWarnings(j, groups, lang)...)
	}
	return w
}

// warningsOf tells what may be wrong with the definition of a job, in lang
// ("ja" or "en"). The job is saved all the same.
func warningsOf(j *store.Job, lang string) []string {
	ja := lang == "ja"
	pick := func(jp, en string) string {
		if ja {
			return jp
		}
		return en
	}
	var w []string
	if gap := runGap(j); len(j.NotifyOn) > 0 && !j.Quiet && gap > 0 && gap < notifyOnGap {
		m := int(gap.Round(time.Minute) / time.Minute)
		w = append(w, pick(fmt.Sprintf("notify_on で実行ごとに知らせます。このジョブは %d 分ほどごとに動くので、お知らせもそのたびに来ます", max(m, 1)),
			fmt.Sprintf("notify_on tells of each run, and the job runs about every %d minutes, so the notifications come as often", max(m, 1))))
	}
	if j.Kind == store.KindPrompt && j.Sandbox != nil && runtime.GOOS == "windows" {
		w = append(w, pick("Windows では Claude Code のサンドボックスが使えないので、sandbox のあるジョブの実行は失敗します",
			"Claude Code has no sandbox on Windows: the runs of a job with sandbox fail"))
	}
	if j.Kind == store.KindPrompt && j.Sandbox != nil && j.PermissionMode == "bypassPermissions" {
		w = append(w, pick("sandbox が囲むのは Bash のコマンドだけです。permission_mode が bypassPermissions なので、Write や Edit などのツールは、確認なしでサンドボックスの外にも書けます",
			"the sandbox holds only the commands of Bash: with permission_mode bypassPermissions, Write, Edit and the other tools write outside it without asking"))
	}
	if j.Kind != store.KindPrompt || j.Check == nil {
		return w
	}
	// Without the sandbox, the commands allowed run with all the rights of
	// acron; in it, they stay in its places and hosts.
	sandboxHint := func(jp, en string) string {
		if j.Sandbox != nil {
			return pick(jp, en)
		}
		return pick(jp+"。sandbox を使うと、コマンドの読み書きとつなぐ先を絞れます", en+"; or run them in a sandbox, which keeps what they read, write and connect to in bounds")
	}
	// The items come from outside: what the prompt job may do with them is
	// what a prompt injection in them may do.
	var unrestricted bool
	var wide, acron []string
	for _, t := range j.AllowedTools {
		switch {
		case unrestrictedBash(t):
			unrestricted = true
		case wideBash(t):
			wide = append(wide, t)
		case acronWriteTool(t):
			acron = append(acron, t)
		}
	}
	if unrestricted {
		w = append(w, sandboxHint("事前チェックの項目は外部のデータです。allowed_tools に制限のない Bash があると、項目に紛れた指示でどんなコマンドでも動きます。Bash(gh pr view:*) のように絞ってください",
			"the items of the check are data from outside, and allowed_tools has unrestricted Bash: an instruction slipped into an item could run any command. Narrow it, such as Bash(gh pr view:*)"))
	}
	if j.Sandbox != nil && j.Sandbox.AllowBash && !unrestricted {
		w = append(w, pick("事前チェックの項目は外部のデータです。sandbox の allow_bash で、項目に紛れた指示でも、サンドボックスの中ならどんなコマンドでも動きます。workdir を書き換えたり、network の先にデータを送ったりできます",
			"the items of the check are data from outside, and the sandbox has allow_bash: an instruction slipped into an item could run any command in the sandbox, which can change the workdir and send data to the hosts of network"))
	}
	if len(wide) > 0 {
		list := strings.Join(wide, ", ")
		w = append(w, sandboxHint("事前チェックの項目は外部のデータです。allowed_tools の "+list+" は、シェルやインタープリター、ほかのコマンドを動かすコマンドを許すので、項目に紛れた指示でどんなコマンドでも動きます。動かすコマンドまで絞ってください",
			"the items of the check are data from outside, and "+list+" in allowed_tools allows a shell, an interpreter or a command that runs other commands: an instruction slipped into an item could run any command. Narrow it to the commands the job runs"))
	}
	if len(acron) > 0 {
		list := strings.Join(acron, ", ")
		w = append(w, pick("事前チェックの項目は外部のデータです。allowed_tools の "+list+" は acron のジョブやグループを変えられるので、項目に紛れた指示で、あとで動き続けるジョブを作れます。読むだけのツール（mcp__acron__list_jobs など）にしてください",
			"the items of the check are data from outside, and "+list+" in allowed_tools can change the jobs or groups of acron: an instruction slipped into an item could make a job that goes on running. Allow the tools that only read, such as mcp__acron__list_jobs"))
	}
	switch j.PermissionMode {
	case "bypassPermissions", "acceptEdits":
		w = append(w, pick("事前チェックの項目は外部のデータです。permission_mode が "+j.PermissionMode+" だと、項目に紛れた指示で確認なしにツールが動きます",
			"the items of the check are data from outside, and permission_mode is "+j.PermissionMode+": an instruction slipped into an item could use tools without asking"))
	case "auto":
		w = append(w, pick("事前チェックの項目は外部のデータです。permission_mode が auto だと、許可していないツールも分類器が認めれば確認なしに動きます。項目に紛れた指示が、分類器にジョブの依頼に沿うと見なされるかもしれません",
			"the items of the check are data from outside, and permission_mode is auto: tools that are not allowed run without asking when the classifier lets them, and an instruction slipped into an item may look to it like part of the request of the job"))
	}
	if !j.Check.Dedupe {
		w = append(w, pick("dedupe: false なので、毎回の実行で同じ項目をまた処理します（claude の費用がかかります）",
			"dedupe is false: each run takes the same items again (and claude costs again)"))
	}
	return w
}

// notifyOnGap is how often the runs of a job that tells of each of them may
// come before its warnings say that the notifications come as often.
const notifyOnGap = 10 * time.Minute

// runGap is the shortest time between the next runs of a job on its
// schedule; 0 when it has fewer than 2.
func runGap(j *store.Job) time.Duration {
	next, err := j.NextN(time.Now(), 4)
	if err != nil || len(next) < 2 {
		return 0
	}
	gap := next[1].Sub(next[0])
	for i := 2; i < len(next); i++ {
		gap = min(gap, next[i].Sub(next[i-1]))
	}
	return gap
}

// unrestrictedBash tells whether the rule t of allowed_tools allows any
// command of Bash: Bash, Bash(*), Bash(*:*), or a rule that begins with a
// wildcard.
func unrestrictedBash(t string) bool {
	cmd, ok := bashRule(t)
	return ok && (cmd == "" || strings.HasPrefix(cmd, "*"))
}

// wideBash tells whether the rule t of allowed_tools allows a command that
// runs any other command: a shell, an interpreter, or a command such as env
// or xargs that runs the command in its arguments.
func wideBash(t string) bool {
	cmd, ok := bashRule(t)
	if !ok {
		return false
	}
	cmd = strings.TrimSuffix(strings.TrimSuffix(cmd, "*"), ":")
	f := strings.Fields(cmd)
	if len(f) == 0 {
		return false
	}
	name := path.Base(f[0])
	if wideCommands[name] {
		return true
	}
	// gh api sends any request with the credentials of gh, and gh alone
	// allows it too.
	return name == "gh" && (len(f) == 1 || f[1] == "api")
}

// wideCommands are the commands that run any other command or code given
// in their arguments or on stdin.
var wideCommands = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true, "csh": true, "tcsh": true,
	"python": true, "python3": true, "node": true, "deno": true, "bun": true, "ruby": true, "perl": true, "php": true, "lua": true, "osascript": true,
	"env": true, "xargs": true, "eval": true, "exec": true, "command": true, "nohup": true, "timeout": true, "nice": true, "time": true, "sudo": true, "su": true,
	"npx": true, "uvx": true, "awk": true,
}

// bashRule is the command of the rule t of allowed_tools when it is a rule
// of Bash: "" for Bash alone, "x:*" for Bash(x:*).
func bashRule(t string) (string, bool) {
	t = strings.TrimSpace(t)
	if t == "Bash" {
		return "", true
	}
	if !strings.HasPrefix(t, "Bash(") || !strings.HasSuffix(t, ")") {
		return "", false
	}
	return strings.TrimSpace(t[len("Bash(") : len(t)-1]), true
}

// acronWriteTool tells whether the rule t of allowed_tools allows a tool of
// the MCP server of acron that changes jobs, groups or items, or runs a job:
// one of those tools, or the whole server.
func acronWriteTool(t string) bool {
	t = strings.TrimSpace(t)
	if t == "mcp__acron" || t == "mcp__acron__*" {
		return true
	}
	name, ok := strings.CutPrefix(t, "mcp__acron__")
	return ok && !acronReadTools[name]
}

// acronReadTools are the tools of the MCP server of acron that change
// nothing.
var acronReadTools = map[string]bool{
	"list_jobs": true, "get_job": true, "get_log": true, "list_events": true, "list_items": true,
	"list_queue": true, "list_runs": true, "list_groups": true, "get_group": true, "dry_run_job": true,
}

// toUsage describes the usage of a job; nil when it did not run.
func toUsage(u store.Usage) *genjobs.JobUsage {
	if u.Runs7d == 0 && u.Cost7d == 0 {
		return nil
	}
	return &genjobs.JobUsage{Runs24h: u.Runs24h, Runs7d: u.Runs7d, CostUsd24h: u.Cost24h, CostUsd7d: u.Cost7d}
}

// groupWarnings tells of the groups of a job in which its runs never start:
// a group that is not defined, or one with fewer slots than the job takes.
// groups is the defined groups, by name.
func groupWarnings(j *store.Job, groups map[string]*store.Group, lang string) []string {
	ja := lang == "ja"
	var w []string
	for _, name := range j.Groups {
		g, ok := groups[name]
		switch {
		case !ok:
			if ja {
				w = append(w, fmt.Sprintf("グループ %s が定義されていません。~/.acron/groups/%s.yaml で定義するまで、このジョブは起動しません", name, name))
			} else {
				w = append(w, fmt.Sprintf("group %s is not defined: the job does not start until ~/.acron/groups/%s.yaml defines it", name, name))
			}
		case max(j.Weight, 1) > g.MaxConcurrent:
			if ja {
				w = append(w, fmt.Sprintf("ジョブは slot を %d 使いますが、グループ %s の slot は %d です。weight を減らすか max_concurrent を増やすまで、このジョブは起動しません", max(j.Weight, 1), name, g.MaxConcurrent))
			} else {
				w = append(w, fmt.Sprintf("the job takes %d slots, but group %s has %d: the job does not start until its weight or max_concurrent of the group changes", max(j.Weight, 1), name, g.MaxConcurrent))
			}
		}
	}
	return w
}
