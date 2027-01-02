package ops

import (
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/Coder8124/logos/internal/deadend"
	"github.com/Coder8124/logos/internal/session"
	"github.com/Coder8124/logos/internal/text"
)

// pageWords is how many words of entries the short page holds, and pageLine
// how long one entry's text runs before it is cut. A long-lived project's full
// history is tens of thousands of words, which nobody is handed at the start
// of a session; the page is the part of it worth that.
const (
	pageWords = 850
	pageLine  = 160
	pageSaid  = 120
)

// page is what the short page showed and what it had no room for.
type page struct {
	shown, words, left int
}

// pagePart is one section of the page, its entries newest first.
type pagePart struct {
	title, left string // left is what its entries are called when left off
	share       int    // words it may take before the others have had theirs
	lines       []string
	shown       int
}

// renderPage is the short page: what the user accepted, what a later session
// confirmed, what is open, then what is new. An entry marked replaced or
// closed is never on it, nor a dead end retired in review.
//
// hist is newest first, and an entry none of it recorded is another worktree's
// and is not this ledger's to show, even one it confirmed: the history below
// has no line for it, so its reason would be nowhere in the file. notes is a warning to put after an entry.
func renderPage(scope string, hist []session.Checkpoint, st session.Standings, retired map[session.EntryRef]bool, notes map[session.EntryRef]string) (string, page) {
	at := make(map[string]int, len(hist))
	for i, c := range hist {
		at[c.Slug] = i
	}
	here := recordedIn(hist)
	type dated struct {
		s       *session.Standing
		last    int  // where in hist it was last recorded or confirmed
		changed bool // it stands in the place of an earlier answer
	}
	changed := map[*session.Standing]bool{}
	for _, s := range st.All() {
		if s.Status == session.StatusReplaced {
			changed[st.Successor(s)] = true
		}
	}
	var live []dated
	for _, s := range st.All() {
		if s.Retired() || retired[s.Ref] || !here[s.Ref] {
			continue
		}
		for i := len(s.Slugs) - 1; i >= 0; i-- { // oldest first
			if n, ok := at[s.Slugs[i]]; ok {
				live = append(live, dated{s, n, changed[s]})
				break
			}
		}
	}
	// What replaced an earlier answer comes before the rest of its section: it
	// is where a reader going by older notes, or by the code's age, is wrong.
	sort.SliceStable(live, func(i, j int) bool {
		if live[i].changed != live[j].changed {
			return live[i].changed
		}
		return live[i].last < live[j].last
	})

	accepted := &pagePart{title: "Accepted by the user", left: "accepted", share: 350}
	confirmed := &pagePart{title: "Confirmed or disputed by a later session", left: "confirmed or disputed", share: 200}
	open := &pagePart{title: "Open questions", left: "open questions", share: 75}
	broken := &pagePart{title: "Known problems", left: "problems", share: 75}
	fresh := &pagePart{title: "New, not yet confirmed", left: "not yet confirmed", share: 150}
	for _, d := range live {
		p := fresh
		switch {
		case d.s.Accepted:
			p = accepted
		case d.s.Ref.Kind == session.KindQuestion:
			p = open
		case d.s.Ref.Kind == session.KindProblem:
			p = broken
		case d.s.Status != session.StatusNew:
			p = confirmed
		}
		p.lines = append(p.lines, pageEntry(st, d.s, hist[d.last].Slug, notes[d.s.Ref]))
	}

	// Each section gets its share first, so a long one cannot push the rest
	// off the page. Then what they did not use goes round again, to new entries
	// before open ones: nobody closes a question they answered in passing, so
	// the older open ones are the likeliest here to be out of date.
	parts := []*pagePart{accepted, confirmed, open, broken, fresh}
	var pg page
	fill := func(p *pagePart, room int) {
		for p.shown < len(p.lines) {
			n := wordCount(p.lines[p.shown])
			if n > room {
				return // not a shorter one from further down instead: the order is the point
			}
			room -= n
			pg.words += n
			p.shown++
		}
	}
	for _, p := range parts {
		fill(p, p.share)
	}
	for _, p := range []*pagePart{accepted, confirmed, fresh, open, broken} {
		fill(p, pageWords-pg.words)
	}

	var b strings.Builder
	var left []string
	for _, p := range parts {
		pg.shown += p.shown
		if n := len(p.lines) - p.shown; n > 0 {
			pg.left += n
			left = append(left, fmt.Sprintf("%d %s", n, p.left))
		}
		if p.shown > 0 {
			fmt.Fprintf(&b, "### %s\n\n%s\n", p.title, strings.Join(p.lines[:p.shown], ""))
		}
	}
	if pg.left == 0 {
		b.WriteString("_Nothing was left off this page._\n\n")
	} else {
		fmt.Fprintf(&b, "_Left off: %d more %s (%s). Search them with `logos context \"<task>\" --project %s`, or read the full history below._\n\n",
			pg.left, plural(pg.left, "entry", "entries"), strings.Join(left, ", "), scope)
	}
	return b.String(), pg
}

// recordedIn is every entry these checkpoints recorded in their own words.
func recordedIn(hist []session.Checkpoint) map[session.EntryRef]bool {
	out := map[session.EntryRef]bool{}
	for _, c := range hist {
		for kind, list := range map[session.EntryKind][]string{
			session.KindDecision: c.Decisions, session.KindDeadEnd: c.Failed,
			session.KindQuestion: c.Questions, session.KindProblem: c.Blockers,
		} {
			for _, t := range list {
				out[session.RefOf(kind, t)] = true
			}
		}
	}
	return out
}

// unspaced is the scripts written without spaces between words.
var unspaced = []*unicode.RangeTable{unicode.Han, unicode.Hiragana, unicode.Katakana,
	unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar}

// wordCount counts words by the spaces between them, and two characters as a
// word in a script that has none: a whole Japanese sentence is one field, and a
// page counted that way held several times what it said it did.
func wordCount(s string) int {
	n := 0
	for _, r := range s {
		if unicode.In(r, unspaced...) {
			n++
		}
	}
	return len(strings.Fields(s)) + n/2
}

// withoutReason is a decision cut before its reason, marked as cut. It is left
// whole where the cut would change what it says: where another clause follows
// the reason, where "because" is part of the point ("not because of speed"),
// and where next to nothing comes before it.
func withoutReason(s string) string {
	what, why, ok := strings.Cut(s, " because ")
	before := strings.Fields(what)
	if !ok || len(before) < 3 || strings.Contains(why, ";") || strings.Contains(why, ". ") {
		return s
	}
	switch strings.ToLower(before[len(before)-1]) {
	case "not", "only", "just", "simply", "partly", "mostly", "mainly":
		return s
	}
	return strings.TrimRight(what, ",;: ") + "…"
}

// pageEntry is one line of the page: the words, cut short, the ID a
// checkpoint's updates call it by, and when it was last recorded or confirmed.
// Not a citation: a checkpoint's path costs more than the words beside it, and
// the history below cites the same ID.
func pageEntry(st session.Standings, s *session.Standing, slug, note string) string {
	words := s.Text
	if s.Ref.Kind == session.KindDecision {
		// The reason is half of most decisions, and the history below has it.
		// Without it the page holds half as many again.
		words = withoutReason(words)
	}
	if s.Ref.Kind == session.KindDeadEnd {
		// The field names of a typed dead end are most of a short line.
		if r := deadend.ParseRecord(words); r.Typed() {
			words = r.Route
			if r.Observation != "" {
				words += " — " + r.Observation
			}
			if r.Alternative != "" {
				words += "; instead: " + r.Alternative
			}
		}
		words = "Ruled out: " + words
	}
	tag := s.ID
	// From the name, not the time: a time is a different day in another time
	// zone, and the page would be too.
	if stamp, _, _ := strings.Cut(path.Base(slug), "-"); len(stamp) == 8 {
		if d, err := time.Parse("20060102", stamp); err == nil {
			tag += ", " + d.Format("2006-01-02")
		}
	}
	line := fmt.Sprintf("- %s (%s)", quote(text.Ellipsize(words, pageLine)), tag)
	if s.Said != "" {
		line += ` — the user: "` + quote(text.Ellipsize(s.Said, pageSaid)) + `"`
	}
	for _, n := range []string{st.Note(s), note} {
		if n != "" {
			line += " ⚠ " + quote(text.Ellipsize(n, pageLine))
		}
	}
	return line + "\n"
}
