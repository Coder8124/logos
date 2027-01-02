package entries

import (
	"cmp"
	"slices"
	"time"

	"github.com/Coder8124/logos/internal/session"
)

const (
	// OldBatch is how many entries `logos review --old` asks about at a time.
	// A project a few months old has hundreds, and a list of hundreds is one
	// nobody starts.
	OldBatch = 10
	// oldAfter is how long an entry waits for a session to confirm it before
	// the user is asked.
	oldAfter = 14 * 24 * time.Hour
)

// Old is every entry only the user can settle: the disputed ones, the ones an
// agent suggested an answer for, and the ones no other session confirmed in
// two weeks. In that order, newest first in each, because the newest are the
// ones still remembered. What the user skipped goes to the end, so the next
// batch is not the same one again.
func Old(st session.Standings, now time.Time) []*session.Standing {
	var out []*session.Standing
	for _, s := range st.All() {
		if s.Retired() {
			continue
		}
		waiting := s.Status == session.StatusNew && s.Last < now.Add(-oldAfter).Unix()
		if waiting || s.Status == session.StatusDisputed || s.Suggested != "" {
			out = append(out, s)
		}
	}
	rank := func(s *session.Standing) int {
		switch {
		case s.Status == session.StatusDisputed:
			return 0
		case s.Suggested != "":
			return 1
		}
		return 2
	}
	slices.SortStableFunc(out, func(a, b *session.Standing) int {
		return cmp.Or(cmp.Compare(a.Skipped, b.Skipped), cmp.Compare(rank(a), rank(b)), cmp.Compare(b.Last, a.Last))
	})
	return out
}
