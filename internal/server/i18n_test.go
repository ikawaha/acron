package server

import (
	"regexp"
	"strings"
	"testing"
)

// Each text of the dashboard is in the dictionary of English once: of two,
// the second takes the place of the first, which is then never shown.
func TestI18nTextsOnce(t *testing.T) {
	entry := regexp.MustCompile(`^\s*"((?:[^"\\]|\\.)*)"\s*:`)
	seen := map[string]int{}
	for i, line := range strings.Split(string(i18nJS), "\n") {
		m := entry.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if first, ok := seen[m[1]]; ok {
			t.Errorf("%q on line %d is on line %d too", m[1], i+1, first)
			continue
		}
		seen[m[1]] = i + 1
	}
	// The test sees the texts, not a file of another form.
	if len(seen) < 100 {
		t.Errorf("%d texts in i18n.js", len(seen))
	}
}
