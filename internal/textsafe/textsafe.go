// Package textsafe makes untrusted text safe to show: text from the
// guest, from the daemon (which may quote the guest), or from anything
// else this project does not control. It is shared by the demo page
// (internal/ui) and the agent tool (internal/agenttool), so both clean
// text the same way.
//
// What "safe" means here: valid UTF-8 (each run of invalid bytes becomes
// U+FFFD), no control characters (so an ANSI escape sequence loses its
// ESC and is inert, a carriage return cannot overwrite a line), no
// characters that reorder text on screen (bidirectional overrides), and
// a length cap that cuts at a character boundary and marks the cut.
package textsafe

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Clean makes a short text (a version, a detail that may quote the
// guest) safe for one line: valid UTF-8, newlines and tabs turned into
// spaces, no control or bidirectional-override characters, at most n
// bytes.
func Clean(s string, n int) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return ' '
		case unicode.IsControl(r), IsBidiControl(r):
			return -1
		}
		return r
	}, s)
	return Cut(s, n)
}

// CleanText is Clean for longer texts that keep their newlines (an
// error from the daemon).
func CleanText(s string, n int) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = Clean(l, n)
	}
	return Cut(strings.Join(lines, "\n"), n)
}

// Output makes a program's output safe to pass on as text: valid UTF-8,
// newlines and tabs kept, every other control character and every
// bidirectional-override character removed, at most n bytes (the cut
// is marked with "…").
func Output(s string, n int) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case unicode.IsControl(r), IsBidiControl(r):
			return -1
		}
		return r
	}, s)
	return Cut(s, n)
}

// Cut cuts s to at most n bytes at a character boundary, and marks the
// cut with "…".
func Cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return Prefix(s, n) + "…"
}

// Prefix returns the longest start of s of at most n bytes that ends at
// a character boundary.
func Prefix(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := n
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// IsBidiControl reports the characters that reorder text on screen
// (U+202A-U+202E, U+2066-U+2069, U+200E, U+200F): guest text could
// use them to make one thing look like another.
func IsBidiControl(r rune) bool {
	return (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) || r == 0x200E || r == 0x200F
}

// MaxClaimedLabel is the most of a claimed client label Caller shows,
// in bytes (the daemon accepts at most 64).
const MaxClaimedLabel = 64

// Caller is the one way a run's caller is shown, in `sandboxctl ps` and
// on the demo page: the UID the daemon took from the socket, then, if
// the caller gave one, its self-reported label after it, quoted with
// strconv.Quote and marked as claimed:
//
//	uid 1000 · via "mcp:claude-code" (claimed)
//
// The label comes from any local program, so it is cut to
// MaxClaimedLabel bytes and quoted: a quote, a backslash or a control
// character in it is escaped, and it can never close its quotes and
// look like a second identity.
func Caller(uid uint32, claimed string) string {
	s := fmt.Sprintf("uid %d", uid)
	if claimed != "" {
		if len(claimed) > MaxClaimedLabel {
			claimed = Prefix(claimed, MaxClaimedLabel) + "..."
		}
		s += " · via " + strconv.Quote(claimed) + " (claimed)"
	}
	return s
}

// Scrubber removes host paths from texts the daemon writes (an error
// that names a run folder, say), so that what is shown or recorded
// holds no absolute host path: the state folder becomes <state>, the
// working folder <repo>, the home folder ~.
type Scrubber struct {
	pairs [][2]string // longest first
}

// NewScrubber builds a Scrubber for the state folder; the working
// folder and the home folder come from the process.
func NewScrubber(stateDir string) *Scrubber {
	s := &Scrubber{}
	add := func(path, name string) {
		if path == "" || path == "/" {
			return
		}
		if abs, err := filepath.Abs(path); err == nil {
			s.pairs = append(s.pairs, [2]string{abs, name})
			if resolved, err := filepath.EvalSymlinks(abs); err == nil && resolved != abs {
				s.pairs = append(s.pairs, [2]string{resolved, name})
			}
		}
	}
	add(stateDir, "<state>")
	if wd, err := os.Getwd(); err == nil {
		add(wd, "<repo>")
	}
	if home, err := os.UserHomeDir(); err == nil {
		add(home, "~")
	}
	add(os.Getenv("XDG_RUNTIME_DIR"), "<runtime>")
	slices.SortStableFunc(s.pairs, func(a, b [2]string) int { return len(b[0]) - len(a[0]) })
	return s
}

// Scrub returns text without the scrubber's paths, cleaned of control
// characters, at most 4 KiB.
func (s *Scrubber) Scrub(text string) string {
	for _, p := range s.pairs {
		text = strings.ReplaceAll(text, p[0], p[1])
	}
	return CleanText(text, 4<<10)
}

// UTF8Carry turns a stream of output chunks into valid UTF-8 text. A
// character split between two chunks is kept whole (its first bytes wait
// for the next chunk); each run of bytes that are not UTF-8 becomes one
// U+FFFD. The zero value is ready to use.
type UTF8Carry struct {
	rest []byte // the start of a character cut off at the end of a chunk
}

// Text returns the text of p (after what was carried), keeping back an
// incomplete character at its end.
func (c *UTF8Carry) Text(p []byte) string {
	b := append(c.rest, p...)
	c.rest = nil
	// Look back at most utf8.UTFMax-1 bytes for the start of the last
	// character; if it is incomplete, carry it.
	for i := len(b) - 1; i >= 0 && i >= len(b)-(utf8.UTFMax-1); i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				c.rest = slices.Clone(b[i:])
				b = b[:i]
			}
			break
		}
	}
	return strings.ToValidUTF8(string(b), "�")
}

// Flush returns what is still carried (an incomplete character at the
// very end of the output), as U+FFFD.
func (c *UTF8Carry) Flush() string {
	if len(c.rest) == 0 {
		return ""
	}
	c.rest = nil
	return "�"
}
