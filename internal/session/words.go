package session

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Coder8124/logos/internal/secret"
	"github.com/Coder8124/logos/internal/untrusted"
)

// An entry is an agent's summary, and a summary loosens: "never touch the
// billing table" becomes "be careful with billing" two sessions later. So an
// entry that came from something the user said can end with their words —
// `Keep SQLite, because it ships in the binary | user: "no servers, ever"` —
// and ingest.CheckWords looks for them in the conversation before they are
// kept as the user's.

// Quote is words an agent says the user said, and the entry they belong to.
type Quote struct {
	ID   string // "" when the line names no entry
	Text string
}

// userWords wants an opening quote mark: `route: ... | user: name` is
// somebody's record, not a quotation. It does not want a closing one: a quote
// left in the entry for a missing mark is one nobody checked. Fields after the
// quote, `| scope: local`, stay with the entry.
var userWords = regexp.MustCompile(`(?is)^(.*?\S)\s*\|\s*user:\s*(["“”'‘’].*?)(\s*\|\s*[a-z_]+:.*)?$`)

const quoteMarks = "\"“”'‘’"

// unquoted takes the marks off a quote, and the full stop an agent put after
// the closing one.
func unquoted(s string) string {
	_, size := utf8.DecodeRuneInString(s)
	s = strings.TrimSpace(s[size:])
	if closed := strings.TrimRight(s, ".,; "); closed != "" {
		if last, size := utf8.DecodeLastRuneInString(closed); strings.ContainsRune(quoteMarks, last) {
			return closed[:len(closed)-size]
		}
	}
	return s
}

// LiftQuotes takes the quotes off the ends of c's entries and updates, and
// returns them. They come off whether or not they turn out to be the user's:
// an entry is identified by its words, and one recorded again without its
// quote has to be the same entry.
func (c *Checkpoint) LiftQuotes() []Quote {
	var out []Quote
	lift := func(line *string, id func(string) string) {
		var said []string
		for m := userWords.FindStringSubmatch(*line); m != nil; m = userWords.FindStringSubmatch(*line) {
			*line = m[1] + m[3]
			said = append(said, unquoted(m[2]))
		}
		// As Commit will write it: masking a token changes the words, and so
		// the ID. After the last quote is off, for the same reason.
		masked, _ := secret.Mask("", *line)
		for _, s := range said {
			out = append(out, Quote{ID: id(untrusted.Inline(masked)), Text: s})
		}
	}
	for _, k := range []EntryKind{KindDecision, KindDeadEnd, KindQuestion, KindProblem} {
		for i := range *c.list(k) {
			lift(&(*c.list(k))[i], func(s string) string { return entryID(RefOf(k, s)) })
		}
	}
	for i := range c.Updates {
		lift(&c.Updates[i], func(s string) string {
			u, err := ParseUpdate(s)
			switch {
			case err != nil:
				return ""
			case u.Verb == verbReplace:
				// Said about the new wording: the old one is what they changed.
				return entryID(RefOf(u.kind(), u.Text))
			}
			return u.ID
		})
	}
	return out
}

var wordsLine = regexp.MustCompile(`^([dxqp]-[0-9a-f]{6}): (.+)$`)

// Line is q as a checkpoint's Words holds it.
func (q Quote) Line() string { return q.ID + ": " + q.Text }

func parseWords(line string) (Quote, bool) {
	m := wordsLine.FindStringSubmatch(line)
	if m == nil {
		return Quote{}, false
	}
	return Quote{ID: m[1], Text: m[2]}, true
}
