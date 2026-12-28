package ingest

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Coder8124/logos/internal/exclude"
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
	typed, err := typedTurns(vault, harness, c.HostSession)
	for _, q := range quotes {
		masked, found := redactText("The user's words", q.Text)
		c.Redactions = append(c.Redactions, found...)
		q.Text = strings.Trim(plainQuotes(masked), "… ")
		words, ok := findWords(typed, q.Text)
		why := ""
		switch {
		case q.ID == "":
			why = "the update it ends names no entry"
		case len(q.Text) < minWords || asksNothing(q.Text):
			why = "too short to show what the user meant"
		case err != nil:
			why = "not checked: " + err.Error()
		case !ok:
			why = "not found in what the user typed in this conversation"
		}
		if why != "" {
			c.Doubted = append(c.Doubted, strings.TrimSpace(fmt.Sprintf("%s (%s): %s", q.ID, why, q.Text)))
			continue
		}
		q.Text = words
		c.Words = append(c.Words, q.Line())
	}
}

// typedTurns is what the user typed in a conversation, newest turn first, a
// line for each of theirs. Masked before it is matched, as the quote is. The
// host's own file first, because the vault's copy may trail it by the very
// message being quoted.
func typedTurns(vault, harness, id string) ([]string, error) {
	if id == "" {
		return nil, fmt.Errorf("the host did not say which conversation this is")
	}
	if strings.TrimSpace(harness) == "" {
		return nil, fmt.Errorf("the host that wrote it is not named")
	}
	s, err := findTranscript(vault, harness, id)
	if err != nil {
		if _, skipped := exclude.IsSkipped(err); skipped {
			return nil, err
		}
		p := session.FindTranscript(vault, id)
		if p == "" {
			return nil, err
		}
		if s, err = transcript.ReadFile(harness, p); err != nil {
			return nil, err
		}
	}
	var out []string
	for i := len(s.Turns) - 1; i >= 0; i-- {
		if s.Turns[i].Role != "user" {
			continue
		}
		said, _ := redactText("transcript", s.Turns[i].Text)
		lines := PersonsLines(said)
		for j := range lines {
			lines[j] = plainQuotes(lines[j])
		}
		if len(lines) > 0 {
			out = append(out, strings.Join(lines, "\n"))
		}
	}
	return out, nil
}

var straight = strings.NewReplacer("“", `"`, "”", `"`, "‘", "'", "’", "'")

// plainQuotes folds what differs between typing and copying: runs of
// whitespace, and the quote marks an editor curls. Letter case stays, because
// changing it is changing the words.
func plainQuotes(s string) string { return strings.Join(strings.Fields(straight.Replace(s)), " ") }

// findWords looks for quote in what the user typed and returns it with "…"
// where it was cut out of a longer sentence: "use Redis" is in "don't use
// Redis", and shown bare it would be the opposite of what they said.
func findWords(typed []string, quote string) (string, bool) {
	if quote == "" {
		return "", false
	}
	for _, turn := range typed {
		// Same length, so a place in one is the same place in the other.
		flat := strings.ReplaceAll(turn, "\n", " ")
		for from := 0; ; {
			i := strings.Index(flat[from:], quote)
			if i < 0 {
				break
			}
			i += from
			end := i + len(quote)
			if !splitsWord(flat, i) && !splitsWord(flat, end) {
				if !startsSentence(turn[:i]) {
					quote = "…" + quote
				}
				if !endsSentence(turn[:end], turn[end:]) {
					quote += "…"
				}
				return quote, true
			}
			_, size := utf8.DecodeRuneInString(flat[i:])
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
	return i > 0 && i < len(s) && inWord(before) && inWord(after)
}

// inWord leaves out the scripts written without spaces, where every cut is
// between two letters and none of them says a word was split.
func inWord(r rune) bool {
	return (unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)) &&
		!unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

const sentenceEnds = ".!?。！？"

func startsSentence(before string) bool {
	said := strings.TrimRight(before, " ")
	if said == "" || strings.HasSuffix(said, "\n") {
		return true
	}
	last, _ := utf8.DecodeLastRuneInString(said)
	// The space matters: the "." in "v1.5" ends nothing.
	return strings.ContainsRune(sentenceEnds, last) && (len(said) < len(before) || last > unicode.MaxASCII)
}

func endsSentence(quoted, after string) bool {
	rest := strings.TrimLeft(after, sentenceEnds)
	if rest == "" || rest[0] == '\n' {
		return true
	}
	last, _ := utf8.DecodeLastRuneInString(quoted + after[:len(after)-len(rest)])
	return strings.ContainsRune(sentenceEnds, last) && (rest[0] == ' ' || last > unicode.MaxASCII)
}
