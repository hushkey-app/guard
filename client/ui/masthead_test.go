package ui

import (
	"testing"
	"unicode/utf8"
)

// The sidebar is the list of pages, so it is the list of pages that need a name
// and a sentence. One without falls back to its path, which reads as a page
// somebody forgot — because it is.
func TestEveryNavRouteHasAMasthead(t *testing.T) {
	for _, group := range navOrder {
		for _, pattern := range group.Patterns {
			masthead, ok := mastheads[pattern]
			if !ok {
				t.Errorf("%s has no masthead", pattern)
				continue
			}
			if masthead.Title == "" || masthead.Sub == "" {
				t.Errorf("%s is missing its title or its sentence", pattern)
			}
		}
	}
}

// The sentence shares a line with the page's buttons and is cut rather than
// wrapped, so one that is too long is one nobody can read the end of.
func TestMastheadSentencesFitTheBar(t *testing.T) {
	for pattern, masthead := range mastheads {
		if n := utf8.RuneCountInString(masthead.Sub); n > 60 {
			t.Errorf("%s: %d characters, and the bar has room for 60: %q", pattern, n, masthead.Sub)
		}
	}
}

func TestMastheadFor(t *testing.T) {
	for path, want := range map[string]string{
		"/":                 "Overview",
		"/cluster/node-7":   "Machine",
		"/settings/backup":  "Backup",
		"/something-new":    "Something-new",
		"/settings/unknown": "Unknown",
	} {
		if got := MastheadFor(path).Title; got != want {
			t.Errorf("MastheadFor(%q) = %q, want %q", path, got, want)
		}
	}
}
