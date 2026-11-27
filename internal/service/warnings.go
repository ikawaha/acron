package service

import (
	"strings"

	genjobs "github.com/ikawaha/acron/gen/jobs"
	"github.com/ikawaha/acron/internal/store"
)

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
	if j.Kind != store.KindPrompt || j.Check == nil {
		return nil
	}
	// The items come from outside: what the prompt job may do with them is
	// what a prompt injection in them may do.
	for _, t := range j.AllowedTools {
		if t := strings.ReplaceAll(t, " ", ""); t == "Bash" || t == "Bash(*)" || t == "Bash(*:*)" {
			w = append(w, pick("事前チェックの項目は外部のデータです。allowed_tools に制限のない Bash があると、項目に紛れた指示でどんなコマンドでも動きます。Bash(gh pr view:*) のように絞ってください",
				"the items of the check are data from outside, and allowed_tools has unrestricted Bash: an instruction slipped into an item could run any command. Narrow it, such as Bash(gh pr view:*)"))
			break
		}
	}
	switch j.PermissionMode {
	case "bypassPermissions", "acceptEdits":
		w = append(w, pick("事前チェックの項目は外部のデータです。permission_mode が "+j.PermissionMode+" だと、項目に紛れた指示で確認なしにツールが動きます",
			"the items of the check are data from outside, and permission_mode is "+j.PermissionMode+": an instruction slipped into an item could use tools without asking"))
	}
	if !j.Check.Dedupe {
		w = append(w, pick("dedupe: false なので、毎回の実行で同じ項目をまた処理します（claude の費用がかかります）",
			"dedupe is false: each run takes the same items again (and claude costs again)"))
	}
	return w
}

// toUsage describes the usage of a job; nil when it did not run.
func toUsage(u store.Usage) *genjobs.JobUsage {
	if u.Runs7d == 0 && u.Cost7d == 0 {
		return nil
	}
	return &genjobs.JobUsage{Runs24h: u.Runs24h, Runs7d: u.Runs7d, CostUsd24h: u.Cost24h, CostUsd7d: u.Cost7d}
}
