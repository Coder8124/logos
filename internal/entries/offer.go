package entries

import (
	"sort"

	"github.com/Coder8124/logos/internal/deadend"
	"github.com/Coder8124/logos/internal/session"
	"github.com/Coder8124/logos/internal/textmatch"
)

// Offered is how many earlier entries a save reply names. The reply is read by
// an agent about to stop, and a longer list is one it skips.
const Offered = 3

const (
	// offerFloor is how much of the shorter statement must be shared, higher
	// than textmatch.Related because each offer asks somebody to go and check.
	offerFloor = 0.6
	// offerWords is how many distinctive words must be shared: two short lines
	// that both say "review" and "merge" are not about the same thing.
	offerWords = 3
	// offerCover is how much of the entry itself those words must be. A
	// five-word commit subject sits whole inside some page-long entry about
	// something else.
	offerCover = 0.3
)

// Offer picks the standing entries a checkpoint, or a commit made since the
// last one, seems to be about: the ones worth asking its agent to confirm,
// replace or close. Similar wording only ever asks. Nothing is changed here.
func Offer(st session.Standings, c session.Checkpoint, commits []string) []*session.Standing {
	type said struct {
		words map[string]bool
		kinds []session.EntryKind
	}
	any := []session.EntryKind{session.KindDecision, session.KindDeadEnd, session.KindQuestion, session.KindProblem}
	var says []said
	for _, d := range c.Decisions {
		says = append(says, said{textmatch.Subject(d), any})
	}
	// What was proven or committed settles a question or a problem, and can
	// make an old decision or dead end untrue.
	for _, v := range c.Verified {
		says = append(says, said{textmatch.Subject(v), []session.EntryKind{session.KindQuestion, session.KindProblem}})
	}
	for _, m := range commits {
		says = append(says, said{textmatch.Subject(m), any})
	}

	type scored struct {
		s     *session.Standing
		score float64
	}
	var found []scored
	for _, s := range st.All() {
		if s.Retired() || s.Accepted || s.Slugs[len(s.Slugs)-1] == c.Slug {
			continue
		}
		// A session commits what it just decided, so its own decision is the
		// closest match every time. Its own question or problem is different:
		// settling one is the ordinary end of a session.
		if (s.Ref.Kind == session.KindDecision || s.Ref.Kind == session.KindDeadEnd) && s.SaidBy(c) {
			continue
		}
		text := s.Text
		if s.Ref.Kind == session.KindDeadEnd {
			text = deadend.ParseRecord(text).Route
		}
		have := textmatch.Subject(text)
		best := 0.0
		for _, it := range says {
			if !hasKind(it.kinds, s.Ref.Kind) {
				continue
			}
			share := textmatch.Overlap(have, it.words)
			shared := share * float64(min(len(have), len(it.words)))
			// Less a hair, for a product of a division that should be whole.
			if share >= offerFloor && shared >= offerWords-0.01 && shared >= offerCover*float64(len(have)) {
				best = max(best, share)
			}
		}
		if best > 0 {
			found = append(found, scored{s, best})
		}
	}
	// Ties go to the older entry: it is the likelier to have gone stale.
	sort.SliceStable(found, func(i, j int) bool { return found[i].score > found[j].score })
	var out []*session.Standing
	for _, f := range found[:min(len(found), Offered)] {
		out = append(out, f.s)
	}
	return out
}

func hasKind(ks []session.EntryKind, k session.EntryKind) bool {
	for _, x := range ks {
		if x == k {
			return true
		}
	}
	return false
}
