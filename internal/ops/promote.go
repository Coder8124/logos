package ops

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Coder8124/logos/internal/entries"
	"github.com/Coder8124/logos/internal/memory"
	"github.com/Coder8124/logos/internal/session"
	"github.com/Coder8124/logos/internal/textmatch"
)

// DecisionHolds is how many later sessions have to say a decision still holds,
// by confirming it or by recording it again, before it is proposed as project
// memory. Sessions, not checkpoints: one session copying its own decision
// forward three times is one opinion.
const DecisionHolds = 2

// checkpointsRef is how a promoted decision cites the checkpoints it came
// from, in the Turn field a transcript-made proposal cites its turn in: the
// queue file already carries that field through a rebuild, and the review
// switch already decides by it.
const checkpointsRef = "checkpoints:"

// Promotion is what one PromoteDecisions pass did.
type Promotion struct {
	Proposed   int // decisions put in the review queue as project memory
	Superseded int // promoted decisions replaced by the accepted one a session named
	Closed     int // promoted decisions closed since, left out of recall
	Reopened   int // closed ones that stand again, back in recall
}

// Add counts another scope's pass in with this one, to report them together.
func (p *Promotion) Add(o Promotion) {
	p.Proposed += o.Proposed
	p.Superseded += o.Superseded
	p.Closed += o.Closed
	p.Reopened += o.Reopened
}

// decided is one decision as a checkpoint recorded it, keyed and tokenised
// once per pass rather than once per comparison.
type decided struct {
	key, text string
	subject   map[string]bool
}

// held is a decision across the window: the newest wording, the checkpoints
// that recorded it newest first, and the oldest and newest of their times.
type held struct {
	decided
	slugs       []string
	when        []int64         // each slug's checkpoint time
	conv        []string        // each slug's host conversation, "" when the host named none
	in          map[string]bool // slugs as a set: were two ever recorded together
	first, last int64

	// confirmed is the checkpoints that said it still holds without recording
	// it again. They count for keeping it, in and last, and never as taking a
	// question up: confirming one decision says nothing against its neighbour.
	confirmed []string
}

// PromoteDecisions turns the decisions that hold on a project into proposed
// project memory, and supersedes a promoted one that a session replaced with
// another promoted one.
//
// A decision lived only in checkpoints, and resume reads a handful of those:
// the project's settled questions fell out of every pack as soon as enough
// checkpoints had landed without restating them. A memory does not age out of
// a window. Proposed, not stored: the review queue is where a machine's
// conclusion waits for a person, or for the review switch — and that holds for
// a reversal too, which is proposed like any decision and replaces the old
// memory only once it is accepted.
//
// Everything it reads is markdown — the checkpoints, and the memory timeline
// log.md restores — so a rebuilt index proposes nothing twice.
func PromoteDecisions(db *sql.DB, vaultDir, project string) (Promotion, error) {
	var done Promotion
	hist, err := session.History(vaultDir, project, session.DecisionWindow)
	if err != nil || len(hist) == 0 {
		return done, err
	}
	seen, err := memory.SeenTexts(db)
	if err != nil {
		return done, err
	}
	// Met by its key, not its exact text: the proposal is worded as the newest
	// checkpoint words it, and a rejected "X" must not come back as "X." the
	// next time an agent adds a full stop.
	met := map[string]bool{}
	for t := range seen {
		met[session.DecisionKey(t)] = true
	}

	base, _, _ := strings.Cut(project, "/")
	accepted, err := entries.Accepted(db, base)
	if err != nil {
		return done, err
	}
	st, err := session.ReadStandings(vaultDir, project, accepted)
	if err != nil {
		return done, err
	}
	// What the user kept in `logos review --old` is accepted like a memory they
	// accepted.
	for _, s := range st.All() {
		if s.Accepted && s.Ref.Kind == session.KindDecision {
			if accepted == nil {
				accepted = map[string]bool{}
			}
			accepted[s.Ref.Key] = true
		}
	}
	mems, err := promotedMemories(db, project)
	if err != nil {
		return done, err
	}
	at := map[string]int64{}
	for _, c := range hist {
		at[c.Slug] = c.TS
	}
	per, _, _ := heldIn(hist, st)

	var failed []error
	propose := func(s *session.Standing) {
		if met[s.Ref.Key] {
			return
		}
		met[s.Ref.Key] = true
		slugs := slices.Clone(s.Slugs)
		slices.Reverse(slugs) // newest first
		text := decisionWording(s.Text)
		m := memory.Memory{
			Text: text, Kind: memory.Context, Project: project, Source: memory.SourceCheckpoints,
			Salience: 0.7, Quarantined: true, Turn: checkpointsRef + strings.Join(slugs, ","),
			// met has already kept out what the user answered.
			Reinstate: true,
		}
		r, err := memory.Store(db, nil, "", &m)
		if err != nil {
			failed = append(failed, fmt.Errorf("could not propose %q: %w", text, err))
		} else if r.Outcome == memory.EvQuarantined {
			done.Proposed++
		}
	}
	for _, s := range st.All() {
		// The newest of its checkpoints that is this project's own: a linked
		// worktree saying it last must not hide that it was said here.
		var last int64
		recent := false
		for i := len(s.Slugs) - 1; i >= 0 && !recent; i-- {
			last, recent = at[s.Slugs[i]]
		}
		if s.Ref.Kind != session.KindDecision || len(s.Held) < DecisionHolds || !recent ||
			s.Retired() || s.Status == session.StatusDisputed || met[s.Ref.Key] {
			continue
		}
		h := &held{decided: decided{key: s.Ref.Key, text: s.Text, subject: textmatch.Subject(s.Text)}, last: last}
		if !reversedAfter(hist, per, h) {
			propose(s)
		}
	}
	// What replaced a decision that is project memory is proposed at once: the
	// old one stands in memory until somebody answers, so waiting for the new
	// one to hold would leave the project remembering what it dropped.
	settled, err := settledDecisions(db, mems)
	if err != nil {
		return done, errors.Join(append(failed, err)...)
	}
	reworded, err := rewordedDecisions(db, project, st)
	if err != nil {
		return done, errors.Join(append(failed, err)...)
	}
	for k, by := range reworded {
		settled[k] = true
		if by.accepted {
			accepted[k] = true
		}
	}
	for _, m := range mems {
		if next := st.Successor(st.Of(session.RefOf(session.KindDecision, m.Text))); next != nil {
			// Met before is no reason to skip one put back after it was replaced:
			// the memory it once was is gone from recall, and the answer it was
			// dropped for would stay there for good. Turned down, or already
			// waiting or standing, still is.
			if !settled[next.Ref.Key] {
				delete(met, next.Ref.Key)
			}
			propose(next)
		}
	}
	// One closed with nothing in its place would otherwise be recalled as
	// current. By a session, only ever one the review switch let in: a session
	// closing what the user accepted is a dispute, not a close. The user can
	// close either. Excluded and not forgotten, so it is
	// still listed and the user can bring it back by pinning it.
	standing := mems[:0:0]
	for _, m := range mems {
		s := st.Of(session.RefOf(session.KindDecision, m.Text))
		if s == nil || s.Status != session.StatusClosed || m.Pin == memory.PinAlways {
			// Closed once and standing again. Lifted only when it was a close
			// that left it out.
			if m.Pin == memory.PinNever && s != nil && !s.Retired() {
				ours, err := memory.ExcludedAsClosed(db, m.ID)
				if err == nil && ours {
					err = memory.Unpin(db, m.ID)
				}
				if err != nil {
					failed = append(failed, fmt.Errorf("could not bring memory #%d back into recall: %w", m.ID, err))
				} else if ours {
					m.Pin = memory.PinNone
					done.Reopened++
				}
			}
			standing = append(standing, m)
			continue
		}
		if m.Pin == memory.PinNever {
			continue
		}
		if err := memory.ExcludeClosed(db, m.ID); err != nil {
			failed = append(failed, fmt.Errorf("could not leave closed memory #%d out of recall: %w", m.ID, err))
			continue
		}
		done.Closed++
	}
	n, err := supersedeReplaced(db, standing, st, accepted, reworded)
	done.Superseded = n
	return done, errors.Join(append(failed, err)...)
}

// settledDecisions is the keys of the decisions there is nothing left to ask
// about: standing in mems, waiting for review, or turned down.
func settledDecisions(db *sql.DB, mems []memory.Memory) (map[string]bool, error) {
	turnedDown, err := memory.DismissedTexts(db)
	if err != nil {
		return nil, err
	}
	waiting, err := memory.Pending(db)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for t := range turnedDown {
		out[session.DecisionKey(t)] = true
	}
	for _, m := range append(waiting, mems...) {
		out[session.DecisionKey(m.Text)] = true
	}
	return out, nil
}

// A rewording is the memory a promoted decision was corrected to.
type rewording struct {
	memory.Memory // zero when the correction was forgotten since
	accepted      bool
}

// rewordedDecisions is, by the key of its old wording, each promoted decision
// whose memory was corrected. The correction is not from a checkpoint and not
// in the ledger's words, so nothing matched it: the old wording was proposed
// again, and what it had replaced stayed in recall.
//
// A memory replaced because a session replaced the decision is not one, and
// reads the same in the timeline. What tells them apart is the ledger: when
// sessions have since replaced or closed the newer one, the old wording is an
// answer put back. Asked of every text on the way and not of the memory there
// now, which may have been forgotten. One replaced by a later text on the way
// is a session taking up the same rewording, and nothing was put back, unless
// that text was itself proposed: then it is the sessions' own replacement.
func rewordedDecisions(db *sql.DB, project string, st session.Standings) (map[string]rewording, error) {
	replaced, err := memory.ReplacedTexts(db, project)
	if err != nil || len(replaced) == 0 {
		return nil, err
	}
	mems, err := memory.AllInProject(db, project)
	if err != nil {
		return nil, err
	}
	byID := map[int64]memory.Memory{}
	for _, m := range mems {
		byID[m.ID] = m
	}
	out := map[string]rewording{}
	for text, by := range replaced {
		dropped := false
		for i, t := range by.Texts {
			s := st.Of(session.RefOf(session.KindDecision, t))
			next := st.Successor(s)
			if next == nil {
				dropped = dropped || s.Retired()
				continue
			}
			takenUp := false
			for j := i + 1; j < len(by.Texts); j++ {
				takenUp = takenUp || !by.Proposed[j] && session.DecisionKey(by.Texts[j]) == next.Ref.Key
			}
			dropped = dropped || !takenUp
		}
		if !dropped {
			out[session.DecisionKey(text)] = rewording{byID[by.ID], by.Accepted}
		}
	}
	return out, nil
}

// promotedMemories is the project's standing memories that came from its
// checkpoints.
func promotedMemories(db *sql.DB, project string) ([]memory.Memory, error) {
	mems, err := memory.AllInProject(db, project)
	if err != nil {
		return nil, err
	}
	var out []memory.Memory
	for _, m := range mems {
		if m.Source == memory.SourceCheckpoints && m.Project == project {
			out = append(out, m)
		}
	}
	return out, nil
}

// heldIn groups a history's decisions by key: each checkpoint's decisions, the
// keys in the order they were first met newest first, and each key's held.
// Shared with the ledger, so both read the same checkpoints the same way.
func heldIn(hist []session.Checkpoint, st session.Standings) (per [][]decided, order []string, byKey map[string]*held) {
	per = make([][]decided, len(hist))
	byKey = map[string]*held{}
	for i, c := range hist { // newest first
		per[i] = decisionsOf(c)
		for _, d := range per[i] {
			h := byKey[d.key]
			if h == nil {
				h = &held{decided: d, in: map[string]bool{}, last: c.TS}
				byKey[d.key] = h
				order = append(order, d.key)
			}
			h.slugs = append(h.slugs, c.Slug)
			h.when = append(h.when, c.TS)
			h.conv = append(h.conv, c.HostSession)
			h.in[c.Slug] = true
			h.first = c.TS
		}
	}
	at := map[string]int64{}
	for _, c := range hist {
		at[c.Slug] = c.TS
	}
	for k, h := range byKey {
		s := st.Of(session.EntryRef{Kind: session.KindDecision, Key: k})
		if s == nil {
			continue
		}
		for _, slug := range s.Slugs {
			if ts, here := at[slug]; here && !h.in[slug] {
				h.in[slug] = true
				h.confirmed = append(h.confirmed, slug)
				h.last = max(h.last, ts)
			}
		}
	}
	return per, order, byKey
}

// replaces is whether r reversed old: the same question, never recorded in
// one checkpoint together, said last, and taken up again after old was last
// said (takenUp).
func replaces(old, r *held) bool { return takenUp(old, r) >= 0 }

// takenUp is the index in r.slugs of the oldest checkpoint at which r took
// the question up after old was last recorded, and -1 when r never did — when
// r is not a reversal of old at all.
//
// Never together is what tells a reversal from a neighbour: two decisions on
// one subject that agents copy forward together are both standing. Beyond
// that, a recording of r after old's last counts only when it is a take-up,
// not r carrying on beside old:
//
//   - r was first said after old's last: nothing recorded r while old stood.
//   - its conversation recorded old earlier: that sitting held old, then
//     moved to r. A reinstatement in one sitting, Redis, Postgres, Redis.
//   - its conversation never recorded r while old stood: a later sitting
//     took r up again after old was said, a reinstatement across sittings.
//
// Timestamps alone cannot tell a reinstatement from two conversations running
// side by side — A at t1..t5 in one, B at t3 in another has the same shape as
// Redis t1, Postgres t2, Redis t3 — and reading the parallel case as a
// reversal marks one standing decision as replaced by the other. So the
// last two need the host's conversation id; a checkpoint whose host named
// none is only ever a take-up by the first.
func takenUp(old, r *held) int {
	if r.last <= old.last || textmatch.Overlap(old.subject, r.subject) < textmatch.Related {
		return -1
	}
	a, b := old.in, r.in
	if len(b) < len(a) {
		a, b = b, a
	}
	for s := range a {
		if b[s] {
			return -1
		}
	}
	fresh := r.first > old.last
	sawOld := map[string]bool{}
	for _, c := range old.conv {
		sawOld[c] = true
	}
	heldR := map[string]bool{} // conversations recording r while old stood
	for i, t := range r.when {
		if t <= old.last {
			heldR[r.conv[i]] = true
		}
	}
	at := -1
	for i, t := range r.when { // newest first, so the last match is the oldest
		if t <= old.last {
			continue
		}
		if c := r.conv[i]; fresh || (c != "" && (sawOld[c] || !heldR[c])) {
			at = i
		}
	}
	return at
}

// saidLater is which of two replacements of one decision stands: the one said
// last, ties to the one first said later and then to the key, so the choice
// never depends on map order.
func saidLater(r, by *held) bool {
	if r.last != by.last {
		return r.last > by.last
	}
	if r.first != by.first {
		return r.first > by.first
	}
	return r.key > by.key
}

// supersessions is, for each of keys that a later decision replaced, the one
// that replaced it last.
//
// One a session replaced or closed is nobody's reversal: marking the decision
// that outlived it would send a reader to the abandoned answer.
func supersessions(keys []string, byKey map[string]*held, st session.Standings) map[string]*held {
	akin := newAkinIndex(byKey)
	out := map[string]*held{}
	for _, k := range keys {
		h := byKey[k]
		var by *held
		for _, r := range akin.candidates(h) {
			if st.Of(session.EntryRef{Kind: session.KindDecision, Key: r.key}).Retired() {
				continue
			}
			if replaces(h, r) && (by == nil || saidLater(r, by)) {
				by = r
			}
		}
		if by != nil {
			out[k] = by
		}
	}
	return out
}

// akinIndex files each decision under the stems of its subject's words
// (textmatch.AkinStem). A decision with no akin word in common with another
// overlaps it by nothing, so only decisions sharing a stem are ever compared:
// comparing every pair was quadratic in a history that only grows.
type akinIndex map[string][]*held

func newAkinIndex(byKey map[string]*held) akinIndex {
	ix := akinIndex{}
	for _, h := range byKey {
		for w := range h.subject {
			st := textmatch.AkinStem(w)
			ix[st] = append(ix[st], h)
		}
	}
	return ix
}

// candidates is every other decision sharing a stem with h, once each.
func (ix akinIndex) candidates(h *held) []*held {
	var out []*held
	seen := map[*held]bool{h: true}
	for w := range h.subject {
		for _, r := range ix[textmatch.AkinStem(w)] {
			if !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
	}
	return out
}

// decisionsOf is a checkpoint's decisions, once each by key.
func decisionsOf(c session.Checkpoint) []decided {
	var out []decided
	in := map[string]bool{}
	for _, d := range c.Decisions {
		k := session.DecisionKey(d)
		// A checkpoint written before placeholders were dropped still says
		// "None this session" on disk, and it is not a decision anybody made.
		if k == "" || in[k] || session.IsPlaceholder(d) {
			continue
		}
		in[k] = true
		out = append(out, decided{key: k, text: strings.Join(strings.Fields(d), " "), subject: textmatch.Subject(d)})
	}
	return out
}

// decisionWording is the text a promoted decision is stored under: worded as
// the review switch recognises a decision.
func decisionWording(text string) string {
	if t := strings.ToLower(text); strings.HasPrefix(t, "decided") || strings.HasPrefix(t, "decision:") {
		return text
	}
	return "Decision: " + text
}

// reversedAfter is whether a checkpoint newer than the last that recorded h
// decided the same question differently — the test resume's "Decided earlier"
// already uses, so what is promoted and what resume hands over agree.
func reversedAfter(hist []session.Checkpoint, per [][]decided, h *held) bool {
	for i, c := range hist {
		if c.TS <= h.last {
			continue
		}
		for _, d := range per[i] {
			if d.key != h.key && textmatch.Overlap(h.subject, d.subject) >= textmatch.Related {
				return true
			}
		}
	}
	return false
}

// supersedeReplaced replaces a promoted decision with the promoted one a
// session named in its place (Standings.Successor). Both have to be standing
// memory, so the replacement went through review like the decision it replaces,
// and one the user accepted gives way only to another the user accepted, never
// to one the review switch let in.
//
// Only ever by name. This used to go by similar wording as well, and took
// decisions the user had accepted out of recall because a later one on a
// neighbouring question was worded like them. Wording is the ledger's note
// that a decision may have been replaced, which somebody can answer.
//
// Through Correct, which folds the old memory into its replacement with its
// uid named, never edited in place: what the project used to hold stays on
// record as what it used to hold.
//
// A replacement corrected since is the memory it was corrected to.
func supersedeReplaced(db *sql.DB, mems []memory.Memory, st session.Standings, accepted map[string]bool, reworded map[string]rewording) (int, error) {
	var n int
	var failed []error
	gone := map[int64]bool{}
	for _, old := range mems {
		was := st.Of(session.RefOf(session.KindDecision, old.Text))
		next := st.Successor(was)
		if next == nil || (accepted[was.Ref.Key] && !accepted[next.Ref.Key]) {
			continue
		}
		i := slices.IndexFunc(mems, func(m memory.Memory) bool {
			return m.ID != old.ID && !gone[m.ID] && session.DecisionKey(m.Text) == next.Ref.Key
		})
		by := reworded[next.Ref.Key].Memory
		if i >= 0 {
			by = mems[i]
		}
		if by.ID == 0 || by.ID == old.ID || gone[by.ID] {
			continue
		}
		c, err := memory.Correct(db, nil, "", old.ID, &memory.Memory{Text: by.Text, Source: memory.SourceCheckpoints})
		if err != nil {
			failed = append(failed, fmt.Errorf("could not supersede memory #%d: %w", old.ID, err))
			continue
		}
		if c.ID != 0 {
			gone[old.ID] = true
			n++
		}
	}
	return n, errors.Join(failed...)
}

// PromotionReceipt is the line a checkpoint adds when the pass did something,
// "" when it did nothing.
func PromotionReceipt(p Promotion) string {
	var said []string
	if p.Proposed > 0 {
		said = append(said, fmt.Sprintf("%d %s that later sessions confirmed, or that would replace one in memory, proposed as project memory (`logos review`)",
			p.Proposed, plural(p.Proposed, "decision", "decisions")))
	}
	if p.Superseded > 0 {
		said = append(said, fmt.Sprintf("%d promoted %s superseded by the one a session replaced it with",
			p.Superseded, plural(p.Superseded, "decision", "decisions")))
	}
	if p.Closed > 0 {
		said = append(said, fmt.Sprintf("%d promoted %s closed, no longer recalled (`logos memory pin <id>` brings one back)",
			p.Closed, plural(p.Closed, "decision", "decisions")))
	}
	if p.Reopened > 0 {
		said = append(said, fmt.Sprintf("%d promoted %s closed earlier and standing again, recalled again",
			p.Reopened, plural(p.Reopened, "decision", "decisions")))
	}
	if len(said) == 0 {
		return ""
	}
	return strings.Join(said, "; ") + "."
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
