package appui

import "testing"

func TestEntryTitleLabel(t *testing.T) {
	for input, want := range map[string]string{
		"": "Untitled entry", " \t ": "Untitled entry", "  Crew notes  ": "  Crew notes  ",
	} {
		if got := entryTitleLabel(input); got != want {
			t.Errorf("entryTitleLabel(%q) = %q, want %q", input, got, want)
		}
	}
}
