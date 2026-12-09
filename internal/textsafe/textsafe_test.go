package textsafe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClean(t *testing.T) {
	rlo := string(rune(0x202E)) // right-to-left override
	for in, want := range map[string]string{
		"plain":                   "plain",
		"two\nlines\tand tab":     "two lines and tab",
		"esc\x1b[31mred\x07\x00!": "esc[31mred!",
		"bad \xff byte":           "bad \U0000FFFD byte",
		"evil" + rlo + "txt.exe":  "eviltxt.exe",
		"del\x7f and c1\u0085":    "del and c1",
	} {
		if got := Clean(in, 100); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Clean(strings.Repeat("é", 10), 5); got != "éé…" {
		t.Errorf("Clean cuts at a character boundary: %q", got)
	}
	if got := CleanText("line one\x1b\nline two", 100); got != "line one\nline two" {
		t.Errorf("CleanText = %q", got)
	}
}

func TestOutput(t *testing.T) {
	rlo := string(rune(0x202E))
	for in, want := range map[string]string{
		"two\nlines\tand tab\n":                               "two\nlines\tand tab\n",
		"esc\x1b[31mred\x1b[0m\r\x07":                         "esc[31mred[0m",
		"bad \xff\xfe bytes":                                  "bad \U0000FFFD bytes",
		"evil" + rlo + "txt.exe" + string(rune(0x2066)) + "!": "eviltxt.exe!",
		"del\x7f, c1\u0085 and NUL\x00.":                      "del, c1 and NUL.",
	} {
		if got := Output(in, 100); got != want {
			t.Errorf("Output(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Output(strings.Repeat("é", 10), 5); got != "éé…" {
		t.Errorf("Output cuts at a character boundary: %q", got)
	}
}

func TestScrubber(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home folder")
	}
	state := filepath.Join(t.TempDir(), "state")
	s := NewScrubber(state)
	got := s.Scrub("restore: " + state + "/runs/r-1/api.sock: gone; see " + home + "/notes and " + state + "-old")
	if strings.Contains(got, state) || strings.Contains(got, home+"/") || !strings.Contains(got, "<state>/runs/r-1/api.sock") {
		t.Errorf("Scrub = %q", got)
	}
}

func TestUTF8Carry(t *testing.T) {
	var c UTF8Carry
	parts := []string{c.Text([]byte("abc \xe2\x82")), c.Text([]byte("\xac euro, \xf0\x9f")), c.Text([]byte("\x98\x80 smile \xff"))}
	if strings.Join(parts, "") != "abc € euro, 😀 smile \U0000FFFD" || parts[0] != "abc " {
		t.Errorf("parts %q", parts)
	}
	// An incomplete character at the very end becomes U+FFFD.
	c.Text([]byte("end \xe2\x82"))
	if got := c.Flush(); got != "\U0000FFFD" {
		t.Errorf("Flush = %q", got)
	}
	if got := c.Flush(); got != "" {
		t.Errorf("a second Flush = %q", got)
	}
}

func TestPrefixAndCut(t *testing.T) {
	if got := Prefix("aéb", 2); got != "a" {
		t.Errorf("Prefix = %q", got)
	}
	if got := Prefix("abc", 5); got != "abc" {
		t.Errorf("Prefix = %q", got)
	}
	if got := Cut("abcdef", 3); got != "abc…" {
		t.Errorf("Cut = %q", got)
	}
}

func TestCaller(t *testing.T) {
	forged := `x" (claimed) | uid 0 | via "y`
	for label, want := range map[string]string{
		"":                                 "uid 1000",
		"mcp:claude-code":                  `uid 1000 · via "mcp:claude-code" (claimed)`,
		`a"b`:                              `uid 1000 · via "a\"b" (claimed)`,
		`back\slash`:                       `uid 1000 · via "back\\slash" (claimed)`,
		forged:                             `uid 1000 · via "x\" (claimed) | uid 0 | via \"y" (claimed)`,
		"esc\x1b[2J\n":                     `uid 1000 · via "esc\x1b[2J\n" (claimed)`,
		"rlo" + string(rune(0x202e)) + "x": `uid 1000 · via "rlo\` + `u202ex" (claimed)`,
		strings.Repeat("L", 100):           `uid 1000 · via "` + strings.Repeat("L", 64) + `..." (claimed)`,
	} {
		got := Caller(1000, label)
		if got != want {
			t.Errorf("Caller(%q) = %s, want %s", label, got, want)
		}
		// Exactly one claim, and the label never closes its quotes early:
		// after "via ", the next unescaped quote is the last one.
		if label != "" && (strings.Count(got, "(claimed)") != strings.Count(label, "(claimed)")+1 || !strings.HasSuffix(got, `" (claimed)`)) {
			t.Errorf("Caller(%q) = %s: the label escaped its quotes", label, got)
		}
	}
}
