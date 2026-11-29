package scheduler

import (
	"fmt"
	"time"
)

// Kinds of Wait: why a queued run does not start.
const (
	WaitRunning   = "running"   // the job is running, started by hand with force
	WaitUndefined = "undefined" // a group of the job is not defined
	WaitTooHeavy  = "too_heavy" // the job takes more slots than a group has
	WaitBehind    = "behind"    // an earlier run waits for a group, and is not overtaken
	WaitSlots     = "slots"     // a group has no free slots
	WaitMinGap    = "min_gap"   // the min_gap of a group since its last start is not over
	WaitCooldown  = "cooldown"  // the cooldown of a group since its last end is not over
	WaitRetry     = "retry"     // a run again of a failed run, which does not start before Until
	WaitBlackout  = "blackout"  // a blackout window of the job or of its groups, until Until
	// WaitLookahead: the run could take its slots, but is expected to keep
	// them past when an earlier run with a deadline (AheadOf) is expected to
	// have them, in a backfill group.
	WaitLookahead = "lookahead"
)

// Wait tells why a queued run waits. Its Kind is empty while the run is
// queued but not looked at yet.
type Wait struct {
	Kind     string
	Group    string
	Used     int       // slots: in use
	Max      int       // slots, too_heavy: the slots of the group
	Weight   int       // too_heavy: the slots the job takes
	Attempt  int       // retry: the attempt it is, of Max
	Until    time.Time // min_gap, cooldown, retry, blackout: when it is over
	Deadline time.Time // when the run is dropped for waiting longer than max_wait; zero for none
	// HoldsBack tells that the run keeps the later runs of its group waiting
	// (WaitBehind): its group is strict, or it waited so long in a backfill
	// group that it is no longer overtaken.
	HoldsBack bool
	// lookahead: the job of the run it keeps the slots for, and its deadline.
	AheadOf       string
	AheadDeadline time.Time
}

// Blocked reports whether the wait does not end by itself: a group of the
// job is not defined, or the job takes more slots than a group has. The
// run waits until the job or the group is changed.
func (w Wait) Blocked() bool { return w.Kind == WaitUndefined || w.Kind == WaitTooHeavy }

// Text tells the reason in words, in lang ("ja" or "en"; others are taken
// as "en"). It is empty for a Wait of no Kind.
func (w Wait) Text(lang string) string {
	ja := lang == "ja"
	pick := func(j, e string) string {
		if ja {
			return j
		}
		return e
	}
	until := w.Until.Local().Format("15:04:05")
	switch w.Kind {
	case WaitRunning:
		return pick("ジョブが実行中です", "the job is running")
	case WaitUndefined:
		return pick(fmt.Sprintf("グループ %s が定義されていません", w.Group), fmt.Sprintf("group %s is not defined", w.Group))
	case WaitTooHeavy:
		return pick(fmt.Sprintf("ジョブは slot を %d 使いますが、グループ %s の slot は %d です", w.Weight, w.Group, w.Max),
			fmt.Sprintf("the job takes %d slots, but group %s has %d", w.Weight, w.Group, w.Max))
	case WaitBehind:
		return pick(fmt.Sprintf("先に待っている実行がグループ %s の slot を待っています", w.Group),
			fmt.Sprintf("an earlier run waits for group %s", w.Group))
	case WaitSlots:
		return pick(fmt.Sprintf("グループ %s: slot %d / %d 使用中", w.Group, w.Used, w.Max),
			fmt.Sprintf("group %s: %d of %d slots in use", w.Group, w.Used, w.Max))
	case WaitMinGap:
		return pick(fmt.Sprintf("グループ %s: 起動の間隔（min_gap）が %s まで空いていません", w.Group, until),
			fmt.Sprintf("group %s: min_gap until %s", w.Group, until))
	case WaitCooldown:
		return pick(fmt.Sprintf("グループ %s: 終了後の間隔（cooldown）が %s まで空いていません", w.Group, until),
			fmt.Sprintf("group %s: cooldown until %s", w.Group, until))
	case WaitBlackout:
		return pick(fmt.Sprintf("起動しない時間帯（blackout）です。%s まで", until),
			fmt.Sprintf("in a blackout window until %s", until))
	case WaitLookahead:
		due := w.AheadDeadline.Local().Format("15:04:05")
		return pick(fmt.Sprintf("グループ %s の slot を、期限 %s のジョブ %s の実行のために空けています（先読み）", w.Group, due, w.AheadOf),
			fmt.Sprintf("group %s: keeps the slots for the run of %s, due %s (lookahead)", w.Group, w.AheadOf, due))
	case WaitRetry:
		return pick(fmt.Sprintf("再試行（%d / %d 回目）を %s から", w.Attempt, w.Max, until),
			fmt.Sprintf("retry (attempt %d of %d) from %s", w.Attempt, w.Max, until))
	}
	return ""
}
