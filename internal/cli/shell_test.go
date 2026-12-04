package cli

import (
	"regexp"
	"strings"
	"testing"
)

// The hook's pass-through case pattern and commandWords list the same words,
// except use, which the hook's *) branch runs.
func TestShellHookPassesThroughCommandWords(t *testing.T) {
	m := regexp.MustCompile(`case "\$\{1:-\}" in\n\s*([^)\n]*)\)`).FindStringSubmatch(shellHookFmt)
	if m == nil {
		t.Fatalf("no pass-through pattern in the hook:\n%s", shellHookFmt)
	}
	words := commandWords()
	pattern := map[string]bool{}
	for _, w := range strings.Split(m[1], "|") {
		if strings.HasPrefix(w, "-") || strings.HasPrefix(w, "__complete") {
			continue
		}
		pattern[w] = true
		if !words[w] {
			t.Errorf("the hook passes %s through, but it is not a command", w)
		}
	}
	for w := range words {
		if w != "use" && !pattern[w] {
			t.Errorf("the command %s is missing from the hook's pass-through pattern", w)
		}
	}
}
