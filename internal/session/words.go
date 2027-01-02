package session

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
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
	ID   string // "" when the line has no entry ID
	Text string
}

// userWords wants an opening quote mark: `route: ... | user: name` is
// somebody's record, not a quotation. It does not want a closing one: a quote
// left in the entry for a missing mark is one nobody checked. Fields after the
// quote, `| scope: local`, stay with the entry.
var userWords = regexp.MustCompile(`(?is)^(.*?\S)\s*\|\s*user:\s*(["“”'‘’].*?)(\s*\|\s*[a-z_]+:.*)?$`)

// anotherUpdate is where a further update starts in what follows a quote.
var anotherUpdate = regexp.MustCompile(`(?i)(?:^|[.,;\n])\s*` + updateHead + `\b`)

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

// splitQuote is the words inside the marks s opens with, and what the agent
// wrote after them, which is the entry's: checked as the user's, it would make
// words they did type look invented.
//
// The last mark that closes nothing else is the quote's: after `a 5" disk"`
// the first would leave half the quote in the entry, unchecked. A mark that
// could as well be a possessive or an inch sign, `the users'` or `5"`, is only
// taken when there is no other, one that punctuation or the end follows before
// one that a word does: agents close their quotes far more often than they
// forget to. Of several that a word follows it is the first, so the agent's
// reason is never lost to the quote. With none at all the closing mark is
// missing, and everything is the quote.
func splitQuote(s string) (words, rest string) {
	first, start := utf8.DecodeRuneInString(s)
	marks := "\"“”"
	if !strings.ContainsRune(marks, first) {
		marks = "'‘’"
	}
	closed, maybe, loose, depth := -1, -1, -1, 0
	for i, r := range s {
		if i == 0 || !strings.ContainsRune(marks, r) {
			continue
		}
		before, _ := utf8.DecodeLastRuneInString(s[:i])
		after, _ := utf8.DecodeRuneInString(s[i+utf8.RuneLen(r):])
		ends := i+utf8.RuneLen(r) == len(s) || unicode.IsSpace(after) || strings.ContainsRune(".,;:", after)
		switch {
		case marks[0] == '\'' && unicode.IsLetter(before) && unicode.IsLetter(after):
			// An apostrophe.
		case r == '“' || r == '‘' || (r != '”' && (unicode.IsSpace(before) || before == '(') && !ends):
			depth++
		case depth > 0:
			depth--
		case (r == '"' && unicode.IsDigit(before)) || (marks[0] == '\'' && unicode.ToLower(before) == 's'):
			if ends && !unicode.IsSpace(after) {
				maybe = i
			} else if ends && loose < 0 {
				loose = i
			}
		default:
			closed = i
		}
	}
	if closed < 0 {
		closed = maybe
	}
	if closed < 0 {
		closed = loose
	}
	if closed < 0 {
		return unquoted(s), ""
	}
	_, size := utf8.DecodeRuneInString(s[closed:])
	words, rest = strings.TrimSpace(s[start:closed]), s[closed+size:]
	if strings.Trim(rest, ".,; ") == "" {
		return words, ""
	}
	if r, _ := utf8.DecodeRuneInString(rest); unicode.IsLetter(r) || unicode.IsDigit(r) {
		rest = " " + rest
	}
	return words, rest
}

// LiftQuotes takes the quotes off the ends of c's entries and updates, and
// returns them. They come off whether or not they turn out to be the user's:
// an entry is identified by its words, and one recorded again without its
// quote has to be the same entry.
func (c *Checkpoint) LiftQuotes() []Quote {
	var out []Quote
	// next is where further updates on the line go; nil for an entry.
	lift := func(line *string, next *[]string, id func(string) string) {
		var said []string
		for m := userWords.FindStringSubmatch(*line); m != nil; m = userWords.FindStringSubmatch(*line) {
			words, rest := splitQuote(m[2])
			if at := anotherUpdate.FindAllStringIndex(rest, -1); next != nil && at != nil {
				for i, a := range at {
					end := len(rest)
					if i+1 < len(at) {
						end = at[i+1][0]
					}
					*next = append(*next, strings.TrimLeft(rest[a[0]:end], ".,; \r\n\t"))
				}
				(*next)[len(*next)-1] += m[3]
				rest, m[3] = strings.TrimRight(rest[:at[0][0]], ".,; \r\n\t"), ""
			}
			// "confirm d-4f2a91, said today" is no update: text after an ID
			// takes a colon, and without one the whole line would do nothing.
			if _, err := ParseUpdate(m[1]); err == nil && rest != "" {
				if _, err := ParseUpdate(m[1] + rest); err != nil {
					rest = ": " + strings.TrimLeft(rest, ".,; \r\n\t")
				}
			}
			*line = m[1] + rest + m[3]
			said = append(said, words)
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
			lift(&(*c.list(k))[i], nil, func(s string) string { return entryID(RefOf(k, s)) })
		}
	}
	// A verified line has no ID, so nothing can be kept beside it. Its quote
	// still comes off, or it would sit there as if somebody had checked it.
	for i := range c.Verified {
		lift(&c.Verified[i], nil, func(string) string { return "" })
	}
	for i := 0; i < len(c.Updates); i++ {
		var next []string
		lift(&c.Updates[i], &next, func(s string) string {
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
		// Inserted, so the loop takes the quotes off it as well.
		c.Updates = slices.Insert(c.Updates, i+1, next...)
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
