package ingest

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Coder8124/logos/internal/exclude"
	"github.com/Coder8124/logos/internal/secret"
	"github.com/Coder8124/logos/internal/session"
	"github.com/Coder8124/logos/internal/transcript"
)

// minWords is the fewest bytes a quote is kept at. "yes" and "do it" are in
// every conversation, and beside an entry they would say the user agreed to
// something the words do not show.
const minWords = 10

// CheckWords takes the quotes off c's entries and, before c is committed,
// sorts them: c.Words for those the user typed in this conversation, c.Doubted
// for the rest with the reason. A quote nobody could check is doubted too.
// It never refuses the checkpoint, which may be the last thing a session does.
func CheckWords(vault string, c *session.Checkpoint, harness string) {
	c.Words, c.Doubted = nil, nil
	quotes := c.LiftQuotes()
	if len(quotes) == 0 {
		return
	}
	typed, private, err := typedTurns(vault, harness, c.HostSession)
	for _, q := range quotes {
		masked, found := redactText("The user's words", q.Text)
		c.Redactions = append(c.Redactions, found...)
		q.Text = strings.Trim(plainQuotes(masked), "… ")
		words, ok := findWords(typed, q.Text)
		why := ""
		switch {
		case q.ID == "":
			why = "the line it ends has no ID to keep the words with"
		case len(q.Text) < minWords || asksNothing(q.Text):
			why = "too short to show what the user meant"
		case err != nil:
			why = "not checked: " + err.Error()
		case !ok:
			why = "not found in what the user typed in this conversation"
		}
		if why != "" && (private || err != nil) {
			// The transcript has "[private]" where the words were, or could not
			// be read at all, so this may be them, copied without the tags.
			because := "part of this conversation is private"
			if !private {
				because = "nothing could show whether it was marked private"
			}
			c.Doubted = append(c.Doubted, strings.TrimSpace(fmt.Sprintf("%s (%s): the quote is left out, because %s", q.ID, why, because)))
			continue
		}
		if why != "" {
			c.Doubted = append(c.Doubted, strings.TrimSpace(fmt.Sprintf("%s (%s): %s", q.ID, why, q.Text)))
			continue
		}
		q.Text = words
		c.Words = append(c.Words, q.Line())
	}
}

// typedTurns is what the user typed in a conversation, newest turn first, and
// whether any of it was marked private or excluded. Masked before it is
// matched, as the quote is. The host's own file first, because the vault's copy
// may trail it by the very message being quoted.
func typedTurns(vault, harness, id string) (typed []string, private bool, err error) {
	if id == "" {
		return nil, false, fmt.Errorf("the host did not say which conversation this is")
	}
	if strings.TrimSpace(harness) == "" {
		return nil, false, fmt.Errorf("the host that wrote it is not named")
	}
	s, err := findTranscript(vault, harness, id)
	if err != nil {
		if _, skipped := exclude.IsSkipped(err); skipped {
			return nil, true, err
		}
		p := session.FindTranscript(vault, id)
		if p == "" {
			return nil, false, err
		}
		if s, err = transcript.ReadFile(harness, p); err != nil {
			return nil, false, err
		}
	}
	for i := len(s.Turns) - 1; i >= 0; i-- {
		if s.Turns[i].Role != "user" {
			continue
		}
		said, _ := redactText("transcript", s.Turns[i].Text)
		private = private || strings.Contains(said, secret.PrivateMarker)
		// One line: a break is not the end of a sentence, and "don't⏎use
		// Redis" has to show where it was cut like any other.
		if line := plainQuotes(strings.Join(PersonsLines(said), "\n")); line != "" {
			typed = append(typed, line)
		}
	}
	return typed, private, nil
}

var straight = strings.NewReplacer("“", `"`, "”", `"`, "‘", "'", "’", "'")

// plainQuotes folds what differs between typing and copying: runs of
// whitespace, and the quote marks an editor curls. Letter case stays, because
// changing it is changing the words.
func plainQuotes(s string) string { return strings.Join(strings.Fields(straight.Replace(s)), " ") }

// findWords looks for quote in what the user typed and returns it with "…"
// where it was cut out of a longer sentence: "use Redis" is in "don't use
// Redis", and shown bare it would be the opposite of what they said. A "?" or
// "!" after it comes along, since without it a question reads as an order.
func findWords(typed []string, quote string) (string, bool) {
	if quote == "" {
		return "", false
	}
	for _, turn := range typed {
		for from := 0; ; {
			i := strings.Index(turn[from:], quote)
			if i < 0 {
				break
			}
			i += from
			end := i + len(quote)
			if !splitsWord(turn, i) && !splitsWord(turn, end) {
				if !startsSentence(turn[:i]) {
					quote = "…" + quote
				}
				rest := strings.TrimLeft(turn[end:], sentenceEnds)
				if marks := turn[end : len(turn)-len(rest)]; strings.ContainsAny(marks, "?!？！") {
					quote, end = quote+marks, end+len(marks)
				}
				if !endsSentence(turn[:end], turn[end:]) {
					quote += "…"
				}
				return quote, true
			}
			_, size := utf8.DecodeRuneInString(turn[i:])
			from = i + size
		}
	}
	return "", false
}

// splitsWord is whether a cut at i goes through a word: "use Go" is not in
// "use Google".
func splitsWord(s string, i int) bool {
	before, _ := utf8.DecodeLastRuneInString(s[:i])
	after, _ := utf8.DecodeRuneInString(s[i:])
	if i == 0 || i == len(s) {
		return false
	}
	// "can" is not in "can't", nor "blocking" in "non-blocking".
	if joins(after) {
		after, _ = utf8.DecodeRuneInString(s[i+1:])
	} else if joins(before) {
		before, _ = utf8.DecodeLastRuneInString(s[:i-1])
	}
	return inWord(before) && inWord(after)
}

func joins(r rune) bool { return r == '\'' || r == '-' }

// inWord leaves out the scripts written without spaces, where every cut is
// between two letters and none of them says a word was split.
func inWord(r rune) bool {
	return (unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)) &&
		!unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

const sentenceEnds = ".!?。！？"

func startsSentence(before string) bool {
	said := strings.TrimRight(before, " ")
	if said == "" {
		return true
	}
	last, _ := utf8.DecodeLastRuneInString(said)
	// The space matters: the "." in "v1.5" ends nothing.
	return strings.ContainsRune(sentenceEnds, last) && (len(said) < len(before) || last > unicode.MaxASCII) && !trailsOff(said)
}

func endsSentence(quoted, after string) bool {
	rest := strings.TrimLeft(after, sentenceEnds)
	if rest == "" {
		return true
	}
	said := quoted + after[:len(after)-len(rest)]
	last, _ := utf8.DecodeLastRuneInString(said)
	return strings.ContainsRune(sentenceEnds, last) && (rest[0] == ' ' || last > unicode.MaxASCII) && !trailsOff(said)
}

// shortened are words written with a full stop that does not end a sentence.
// "no." is left out: it ends one far more often than it means "number".
var shortened = map[string]bool{"vs": true, "etc": true, "approx": true, "incl": true, "esp": true,
	"cf": true, "eg": true, "ie": true, "mr": true, "mrs": true, "ms": true, "dr": true, "st": true}

// trailsOff is whether the full stop said ends with is an abbreviation's or an
// ellipsis's: "never add a server, e.g. use Redis" cut there reads as the
// opposite. A cut shown where there was none costs nothing.
func trailsOff(said string) bool {
	word, dotted := strings.CutSuffix(said, ".")
	if !dotted {
		return false
	}
	if strings.HasSuffix(word, ".") {
		return true
	}
	word = strings.TrimLeft(word[strings.LastIndex(word, " ")+1:], `("'`)
	if shortened[strings.ToLower(word)] {
		return true
	}
	for _, part := range strings.Split(word, ".") {
		if r, size := utf8.DecodeRuneInString(part); size != len(part) || !unicode.IsLetter(r) {
			return false
		}
	}
	return true
}
