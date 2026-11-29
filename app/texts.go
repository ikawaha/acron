package main

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// texts are the words of the app, in the language of the daemon (lang of
// its config.yaml), or of the system before the daemon tells.
type texts struct {
	lang                              string
	openSummary, openDashboard, onTop string
	atLogin                           string
	quit, down, stalled, allWell      string
	attention                         string // with the failing jobs and the runs that cannot start
	downBody, downRetry               string
}

func textsFor(lang string) texts {
	if lang == "ja" {
		return texts{lang: "ja",
			openSummary: "まとめを開く", openDashboard: "ダッシュボードを開く", onTop: "常に手前に表示", atLogin: "ログイン時に起動", quit: "acron を終了",
			down: "acron のデーモンにつながりません", stalled: "スケジューラが止まっています（acron restart）", allWell: "acron: 要対応のジョブはありません",
			attention: "acron: 失敗 %d、起動不可 %d",
			downBody:  "acron のデーモンにつながりません。動いていなければ、起動してください。",
			downRetry: "5 秒ごとにつなぎ直します。",
		}
	}
	return texts{lang: "en",
		openSummary: "Open the summary", openDashboard: "Open the dashboard", onTop: "Keep on top", atLogin: "Start at login", quit: "Quit acron",
		down: "The acron daemon does not answer", stalled: "The scheduler is stuck (acron restart)", allWell: "acron: no jobs to see to",
		attention: "acron: %d failing, %d cannot start",
		downBody:  "The acron daemon does not answer. Start it if it is not running.",
		downRetry: "The app tries again every 5 seconds.",
	}
}

// systemLang is ja when the system prefers Japanese, else en.
func systemLang() string {
	for _, v := range []string{os.Getenv("ACRON_LANG"), os.Getenv("LC_ALL"), os.Getenv("LANG")} {
		if v != "" {
			return langOf(v)
		}
	}
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("defaults", "read", "-g", "AppleLanguages").Output(); err == nil {
			for _, f := range strings.FieldsFunc(string(out), func(r rune) bool { return strings.ContainsRune("(),\" \n", r) }) {
				return langOf(f)
			}
		}
	}
	return "en"
}

func langOf(v string) string {
	if strings.HasPrefix(strings.ToLower(v), "ja") {
		return "ja"
	}
	return "en"
}
