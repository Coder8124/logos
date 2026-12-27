package session

import (
	"regexp"
	"slices"
	"strings"
)

// ReadCheckpoint is ParseCheckpoint for a reader that shows or searches what a
// checkpoint says: the lists come back as the agent meant them, with a host's
// leftover markup taken out (see Repair).
//
// ParseCheckpoint stays the exact inverse of Markdown, because an auto record
// is parsed, changed and written back, and a repair there would edit a file
// nobody asked to have edited. The file keeps what it says; only the reading
// of it is repaired.
func ReadCheckpoint(raw string) Checkpoint {
	c := ParseCheckpoint(raw)
	c.Repaired = c.Repair()
	return c
}

var (
	// leakedParam is a host's own call syntax where one argument ran into the
	// next: a list that was meant to end, and the name of the one after it.
	leakedParam = regexp.MustCompile(`<(?:antml:)?parameter name="([a-z_]+)">`)
	// leakedEnd closes an argument. Only ever looked for at the end of a line
	// and by a field's own name, so a line that talks about a tag keeps it.
	leakedEnd   = regexp.MustCompile(`\s*</(?:antml:)?([a-z_]+)>$`)
	betweenItem = regexp.MustCompile(`</item>\s*<item>`)
)

// Repair puts right what a host's tool-call syntax did to a checkpoint's
// lists, and returns how many lines it changed.
//
// Some hosts send a list as text, "<item>a; b</item>", and argList cut that at
// every semicolon: one decision was saved as two, "<item>a" and "b</item>", and
// both were searched, listed and promoted as if somebody had decided them. In
// another, the failed list ran into the end of decisions with its parameter tag
// still on, so a dead end was filed as a decision. Nothing is dropped: tags go,
// pieces of one item are joined, and a list filed under another's name moves.
func (c *Checkpoint) Repair() int {
	lists := []struct {
		name string
		at   *[]string
	}{
		{"decisions", &c.Decisions}, {"failed", &c.Failed}, {"verified", &c.Verified},
		{"blockers", &c.Blockers}, {"updates", &c.Updates}, {"commands", &c.Commands}, {"questions", &c.Questions}, {"files", &c.Files},
	}
	named := map[string]*[]string{}
	for _, l := range lists {
		named[l.name] = l.at
	}
	n, verified := 0, c.Verified
	// Leaks first: a list that arrives this way may carry its own item tags.
	// Everything is taken out before anything is put back, or a list already
	// walked would be handed lines nobody looks at again.
	moved := map[string][]string{}
	for _, l := range lists {
		kept, changed := unleak(l.name, *l.at, named, moved)
		if n += changed; changed > 0 {
			*l.at = kept
		}
	}
	for name, items := range moved {
		*named[name] = append(*named[name], items...)
	}
	for _, l := range lists {
		joined, changed := joinItems(*l.at)
		if n += changed; changed > 0 {
			*l.at = joined
		}
	}
	if n > 0 {
		c.Unseen = remark(c.Unseen, verified, c.Verified)
	}
	return n
}

// remark carries the "not in the activity log" marks over to repaired lines. A
// mark is the verified line's own text, so repairing one without the other
// would show an unproven claim as proven.
func remark(unseen, was, now []string) (out []string) {
	for _, u := range unseen {
		if !slices.Contains(was, u) || slices.Contains(now, u) {
			out = append(out, u)
			continue
		}
		bare := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(trimEnd(u, "verified"), "<item>"), "</item>"))
		for _, line := range now {
			if bare != "" && strings.Contains(line, bare) && !slices.Contains(out, line) {
				out = append(out, line)
			}
		}
	}
	return out
}

// unleak returns the lines of the list called name that belong to it, adding
// those that follow another list's parameter tag to moved under that name. A
// tag naming anything else is left as written: guessing where it goes would
// lose the line, and an ugly line is still one a reader can use.
func unleak(name string, items []string, named map[string]*[]string, moved map[string][]string) (kept []string, changed int) {
	to := name
	put := func(s string) {
		if s = strings.TrimSpace(s); s == "" {
			return
		}
		if to == name {
			kept = append(kept, s)
		} else {
			moved[to] = append(moved[to], s)
		}
	}
	for _, it := range items {
		was, from := it, to
		for {
			at := leakedParam.FindStringSubmatchIndex(it)
			// Only where a tag can leak: at the start of a line, or straight
			// after the end of the argument before it.
			if at == nil || named[it[at[2]:at[3]]] == nil ||
				(strings.TrimSpace(it[:at[0]]) != "" && trimEnd(it[:at[0]], to) == strings.TrimSpace(it[:at[0]])) {
				break
			}
			put(trimEnd(it[:at[0]], to))
			to, it = it[at[2]:at[3]], it[at[1]:]
		}
		it = trimEnd(it, to)
		put(it)
		if it != strings.TrimSpace(was) || from != name {
			changed++
		}
	}
	return kept, changed
}

// trimEnd takes the closing tags of the argument called name off the end of s.
func trimEnd(s, name string) string {
	s = strings.TrimSpace(s)
	for {
		m := leakedEnd.FindStringSubmatchIndex(s)
		if m == nil {
			return s
		}
		if tag := s[m[2]:m[3]]; tag != name && tag != "parameter" && tag != "invoke" {
			return s
		}
		s = s[:m[0]]
	}
}

// joinItems takes <item> tags off, joining the pieces of an item that was cut.
//
// Only a pair counts. A line that opens an item nothing closes loses the tag
// and joins nothing, because the lines after it may be other decisions; one
// that merely ends in "</item>" is somebody writing about markup.
func joinItems(items []string) (out []string, changed int) {
	var open []string // the pieces since an <item> not yet closed
	flush := func() {
		out = append(out, open...)
		open = nil
	}
	for _, line := range items {
		for _, it := range strings.Split(betweenItem.ReplaceAllString(line, "</item>\x00<item>"), "\x00") {
			rest, opens := strings.CutPrefix(strings.TrimSpace(it), "<item>")
			if opens {
				flush()
			} else if open == nil {
				out = append(out, it)
				continue
			}
			body, closes := strings.CutSuffix(rest, "</item>")
			if opens || closes {
				changed++
			}
			if body = strings.TrimSpace(body); body != "" {
				open = append(open, body)
			}
			if closes {
				if len(open) > 0 {
					out = append(out, strings.Join(open, "; "))
				}
				open = nil
			}
		}
	}
	flush()
	return out, changed
}

// nothingRuledOut opens a failed entry whose author says there was no dead end
// and then says something else. It has to be a sentence of its own: "nothing
// ruled out but the cache" is not one.
var nothingRuledOut = regexp.MustCompile(`(?i)^(?:nothing (?:was )?ruled out|no approach(?:es)? (?:was |were )?(?:abandoned|ruled out)|none)(?: (this (?:session|stretch|time)|yet|so far|today))?\s*[.;:]`)

// IsDeadEnd reports whether a failed entry is one. "Nothing ruled out; no code
// changed" was listed and searched as an approach somebody had tried.
//
// Not used when saving: what follows the first sentence is still something the
// agent wanted kept, so the file has it and only the dead ends leave it out.
func IsDeadEnd(s string) bool {
	if IsPlaceholder(s) {
		return false
	}
	s = strings.TrimSpace(s)
	m := nothingRuledOut.FindStringSubmatchIndex(s)
	if m == nil {
		return true
	}
	// "None: ..." alone is too little to go on. A record after the opening
	// sentence, or an exception to it, is a dead end whatever that sentence says.
	rest := strings.ToLower(s[m[1]:])
	return (strings.EqualFold(s[:4], "none") && m[2] < 0) || strings.Contains(rest, "route:") ||
		strings.Contains(rest, "except") || strings.Contains(rest, " but ")
}
