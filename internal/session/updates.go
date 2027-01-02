package session

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/Coder8124/logos/internal/text"
	"github.com/Coder8124/logos/internal/textmatch"
)

// EntryKind is which list of a checkpoint an entry was recorded in.
type EntryKind string

const (
	KindDecision EntryKind = "decision"
	KindDeadEnd  EntryKind = "ruled out"
	KindQuestion EntryKind = "open question"
	KindProblem  EntryKind = "problem"
)

// letters open an entry's ID, so an ID says what it names and `replace` knows
// which list its new wording belongs in without looking anything up.
var letters = map[EntryKind]string{KindDecision: "d", KindDeadEnd: "x", KindQuestion: "q", KindProblem: "p"}

// EntryRef is what makes two recordings the same entry: its kind, and its
// words with the differences that do not matter folded away.
type EntryRef struct {
	Kind EntryKind
	Key  string
}

// RefOf is the entry a line in a checkpoint's list records.
func RefOf(kind EntryKind, text string) EntryRef {
	if kind == KindDecision {
		return EntryRef{kind, DecisionKey(text)}
	}
	return EntryRef{kind, ReviewKey(text)}
}

// entryID names an entry by its kind and words alone. Not by the checkpoint
// that first recorded it: a restored or imported checkpoint with an earlier
// date, or deleting the first one, would give the entry a new ID, and every
// update already written against the old one would stop applying. IDs are
// looked up within one project, where kind and words already say which entry.
// Six characters, because four clash 15 times in this repository's own history.
func entryID(ref EntryRef) string {
	h := sha256.Sum256([]byte(string(ref.Kind) + "\x00" + ref.Key))
	return letters[ref.Kind] + "-" + hex.EncodeToString(h[:3])
}

// Update verbs.
const (
	verbConfirm = "confirm"
	verbReplace = "replace"
	verbClose   = "close"
	// A suggestion changes nothing: it is what an agent would answer about an
	// old entry, for the user to agree with or not in `logos review --old`.
	verbSuggestKeep  = "suggest keep"
	verbSuggestClose = "suggest close"
)

// Update is one line of a checkpoint's updates: what this session says about
// something an earlier one recorded.
type Update struct {
	Verb string
	ID   string
	// Text is the new wording for a replace, the reason for a close or a
	// suggestion.
	Text string
}

// updateHead allows a list marker in front: agents number their updates.
const updateHead = "(?:(?:\\d{1,3}[.)]|[-*+•])\\s+)?(confirm|replace|close|suggest keep|suggest close)\\s+[`\\[(]*([dxqp]-[0-9a-f]{6})"

var updateLine = regexp.MustCompile("^(?i)" + updateHead + "[`\\])]*\\s*(?:[:—–-]+\\s*(.*))?$")

// ParseUpdate reads one updates line. The error is for the agent that wrote
// it, and names the form that would have worked.
func ParseUpdate(line string) (Update, error) {
	m := updateLine.FindStringSubmatch(textmatch.Flatten(line))
	if m == nil {
		return Update{}, fmt.Errorf("not `confirm <id>`, `replace <id>: <new wording>` or `close <id>: <reason>`")
	}
	u := Update{Verb: strings.ToLower(m[1]), ID: strings.ToLower(m[2]), Text: strings.TrimSpace(m[3])}
	if u.Verb == verbReplace && (u.Text == "" || IsPlaceholder(u.Text)) {
		return Update{}, fmt.Errorf("a replace needs the new wording: `replace %s: <new wording>`", u.ID)
	}
	if u.Suggests() && (u.Text == "" || IsPlaceholder(u.Text)) {
		return Update{}, fmt.Errorf("a suggestion needs its reason, for the user to judge: `%s %s: <reason>`", u.Verb, u.ID)
	}
	return u, nil
}

// Suggests is whether the line only says what the user might decide.
func (u Update) Suggests() bool { return u.Verb == verbSuggestKeep || u.Verb == verbSuggestClose }

// kind is the kind of entry an update's ID names.
func (u Update) kind() EntryKind {
	for k, l := range letters {
		if strings.HasPrefix(u.ID, l+"-") {
			return k
		}
	}
	return ""
}

// carryReplacements puts each replacement's wording in the list it belongs to.
// Every reader of checkpoints, older versions of Logos included, then sees the
// new decision as the decision it is, and one whose ID turns out to be wrong
// is still recorded.
func (c *Checkpoint) carryReplacements() {
	for _, line := range c.Updates {
		u, err := ParseUpdate(line)
		if err != nil || u.Verb != verbReplace {
			continue
		}
		list := c.list(u.kind())
		ref := RefOf(u.kind(), u.Text)
		if !recordedIn(*list, ref) {
			*list = append(*list, u.Text)
		}
	}
}

func recordedIn(list []string, ref EntryRef) bool {
	for _, have := range list {
		if RefOf(ref.Kind, have) == ref {
			return true
		}
	}
	return false
}

func (c *Checkpoint) list(k EntryKind) *[]string {
	switch k {
	case KindDecision:
		return &c.Decisions
	case KindDeadEnd:
		return &c.Failed
	case KindQuestion:
		return &c.Questions
	}
	return &c.Blockers
}

// Status is where an entry stands now.
type Status string

const (
	StatusNew       Status = "new"
	StatusConfirmed Status = "confirmed" // a later session said it still holds
	StatusAccepted  Status = "accepted"  // the user said so, in review
	StatusReplaced  Status = "replaced"
	StatusClosed    Status = "closed"
	StatusDisputed  Status = "disputed" // two sessions disagree
)

// Standing is what the checkpoints together say about one entry.
type Standing struct {
	ID     string
	Ref    EntryRef
	Text   string // as last recorded
	Said   string // the user's own words behind it, "" when none were kept
	Status Status
	// Agent, At and Reason say who closed, replaced or disputed it, when and
	// why. Other is the entry that replaced it, or that it is disputed with.
	Agent  string
	At     int64
	Reason string
	Other  string
	// Accepted holds through a dispute: it is why the entry was not changed.
	Accepted bool
	// Instead is the entry a session would have put in the place of this
	// accepted one, for the user to decide on.
	Instead string
	// Held is the sittings, other than the one that first recorded it, that
	// confirmed it or recorded it again; Slugs is every checkpoint that did
	// either, or recorded it first. Oldest first.
	Held  []string
	Slugs []string
	// Last is when a checkpoint last recorded or confirmed it, Skipped when the
	// user last passed over it in `logos review --old`.
	Last    int64
	Skipped int64
	// Suggested is "keep" or "close" when an agent suggested that to the user
	// and they have not answered since; SuggestedBy and SuggestedWhy go with it.
	Suggested    string
	SuggestedBy  string
	SuggestedWhy string

	first  string // sitting that first recorded it
	by     string // sitting that closed or replaced it
	heldBy string // sitting that disputed that
}

// Retired is whether the entry no longer speaks for the project.
func (s *Standing) Retired() bool {
	return s != nil && (s.Status == StatusReplaced || s.Status == StatusClosed)
}

// Outcome is what became of one updates line.
type Outcome struct {
	Line  string
	Entry *Standing // nil when the line changed nothing
	// Problem is why it changed nothing, or why the entry was left standing.
	Problem string
}

// Standings is where every entry of one project stands.
type Standings struct {
	byRef map[EntryRef]*Standing
	byID  map[string][]*Standing
	order []*Standing
	// outcomes is by checkpoint slug.
	outcomes map[string][]Outcome
}

// Of is where an entry stands, nil for one no checkpoint recorded.
func (s Standings) Of(ref EntryRef) *Standing { return s.byRef[ref] }

// All is every entry, in the order they were first recorded.
func (s Standings) All() []*Standing { return s.order }

// Outcomes is what became of a checkpoint's updates.
func (s Standings) Outcomes(slug string) []Outcome { return s.outcomes[slug] }

// Retired is whether a line in a checkpoint's list has been replaced or closed.
func (s Standings) Retired(kind EntryKind, text string) bool {
	return s.Of(RefOf(kind, text)).Retired()
}

// ReadStandings works out where a project's entries stand from all of its
// checkpoints, linked worktrees included. accepted is the DecisionKeys the
// user accepted in review; nil when the caller has no memories to ask. A dead
// end the user retired with `logos review --stale` is closed here too.
func ReadStandings(vaultDir, project string, accepted map[string]bool) (Standings, error) {
	base, _, _ := strings.Cut(project, "/")
	scopes, err := WithWorktrees(vaultDir, base)
	if err != nil {
		return Standings{}, err
	}
	var all []Checkpoint
	kept := map[string]bool{} // dead ends with a copy no review retired
	for _, sc := range scopes {
		hist, err := History(vaultDir, sc, 0)
		if err != nil {
			return Standings{}, fmt.Errorf("reading %s's checkpoints: %w", sc, err)
		}
		reviews, err := Reviews(vaultDir, sc)
		if err != nil {
			return Standings{}, fmt.Errorf("reading %s's review verdicts: %w", sc, err)
		}
		for _, c := range hist {
			for _, f := range c.Failed {
				k := ReviewKey(f)
				if gone, _ := reviews[k].For(c.TS, c.Git.Commit); !gone {
					kept[k] = true
				}
			}
		}
		all = append(all, hist...)
	}
	answers, err := Answers(vaultDir, base)
	if err != nil {
		return Standings{}, err
	}
	st := StandingsOf(all, accepted, answers...)
	for _, s := range st.order {
		if s.Ref.Kind == KindDeadEnd && !s.Retired() && !kept[s.Ref.Key] {
			s.Status, s.Reason, s.Agent, s.At, s.Other = StatusClosed, "retired with `logos review --stale`", "", 0, ""
		}
	}
	return st, nil
}

// Note says why an entry is not simply standing: what replaced it, why it was
// closed, or what it is disputed with. "" for one that stands. It carries the
// other entry's words because an ID is no use to a reader who cannot look it
// up, and those are some agent's text: render it as such. Control characters are
// taken out here, because a save reply prints it straight to a terminal.
func (st Standings) Note(s *Standing) string {
	return noControl(st.note(s))
}

func (st Standings) note(s *Standing) string {
	if s == nil {
		return ""
	}
	other := ""
	if o := st.ByID(s.Other); o != nil {
		other = o.ID + ": " + text.Ellipsize(o.Text, noteCap)
	}
	reason := ""
	if s.Reason != "" {
		reason = ": " + text.Ellipsize(s.Reason, noteCap)
	}
	switch s.Status {
	case StatusReplaced:
		return "replaced by " + other
	case StatusClosed:
		if s.by == userSitting {
			return "closed by the user"
		}
		return "closed" + reason
	case StatusDisputed:
		switch {
		case other != "":
			return "disputed with " + other
		case s.by == userSitting:
			return "the user closed it and a later session still records it"
		case s.Accepted:
			return "the user accepted it and a later session would change it" + reason
		}
		return "one session closed it and another still records it" + reason
	}
	return ""
}

// noteCap is how much of another entry a note quotes.
const noteCap = 160

// Successor is the entry that stands in the place of a replaced one, at the
// end of however many replacements, or the one a session wants in the place of
// one the user accepted. nil when there is neither.
func (st Standings) Successor(s *Standing) *Standing {
	if s == nil {
		return nil
	}
	if s.Instead != "" {
		s = st.ByID(s.Instead)
	} else if s.Status != StatusReplaced {
		return nil
	}
	for seen := map[*Standing]bool{}; s != nil && s.Status == StatusReplaced; {
		if seen[s] {
			return nil
		}
		seen[s] = true
		s = st.ByID(s.Other)
	}
	if s == nil || s.Status == StatusClosed {
		return nil
	}
	return s
}

// SaidBy is whether the session that wrote c is one that recorded or confirmed
// the entry: asking it about its own words is asking what it just said.
func (s *Standing) SaidBy(c Checkpoint) bool {
	who := sitting(c)
	return who == s.first || slices.Contains(s.Held, who)
}

// OnlyUpdates is whether all a checkpoint records is what became of earlier
// entries: an agent answering the save reply after its real checkpoint. That
// is not where work stopped, and a resume built on it would open with nothing.
// Task, intent and files are not counted: they say what the work was, and
// Commit fills some of them in.
func (c Checkpoint) OnlyUpdates() bool {
	if len(c.Updates) == 0 || c.State != "" || c.Next != "" || c.HandoffTo != "" ||
		len(c.Verified) > 0 || len(c.Commands) > 0 {
		return false
	}
	carried := Checkpoint{Updates: c.Updates}
	carried.carryReplacements()
	for _, k := range []EntryKind{KindDecision, KindDeadEnd, KindQuestion, KindProblem} {
		for _, t := range *c.list(k) {
			if !recordedIn(*carried.list(k), RefOf(k, t)) {
				return false
			}
		}
	}
	return true
}

// LastWork is where a project's work stopped: its newest checkpoint that is
// more than answers about earlier entries, or the newest of all when every
// recent one is only that. nil when there is none.
func LastWork(vaultDir, project string) (*Checkpoint, error) {
	recent, err := History(vaultDir, project, UpdatesReach)
	if err != nil || len(recent) == 0 {
		return nil, err
	}
	i := max(slices.IndexFunc(recent, func(c Checkpoint) bool { return !c.OnlyUpdates() }), 0)
	return &recent[i], nil
}

// UpdatesReach is how many checkpoints back a reader looks for one that is
// more than updates.
const UpdatesReach = 12

// Prune returns c without the entries later sessions replaced or closed,
// and the ones it left out. c itself is not changed.
func (st Standings) Prune(c Checkpoint) (Checkpoint, []*Standing) {
	var out []*Standing
	for _, k := range []EntryKind{KindDecision, KindDeadEnd, KindQuestion, KindProblem} {
		list := c.list(k)
		var keep []string
		for _, t := range *list {
			if st.Retired(k, t) {
				out = append(out, st.Of(RefOf(k, t)))
				continue
			}
			keep = append(keep, t)
		}
		*list = keep
	}
	return c, out
}

// StandingsOf replays checkpoints oldest first. Nothing it works out is
// stored: the updates are lines in the checkpoints, so deleting the index
// loses none of this. answers are what the user said in `logos review --old`,
// oldest first, each taken after every checkpoint up to its own second.
func StandingsOf(cps []Checkpoint, accepted map[string]bool, answers ...Answer) Standings {
	st := Standings{byRef: map[EntryRef]*Standing{}, byID: map[string][]*Standing{}, outcomes: map[string][]Outcome{}}
	cps = append([]Checkpoint(nil), cps...)
	sort.SliceStable(cps, func(i, j int) bool {
		if cps[i].TS != cps[j].TS {
			return cps[i].TS < cps[j].TS
		}
		if a, b := path.Base(cps[i].Slug), path.Base(cps[j].Slug); a != b {
			return a < b
		}
		return cps[i].Slug < cps[j].Slug
	})
	for _, c := range cps {
		for len(answers) > 0 && answers[0].TS < c.TS {
			st.Answer(answers[0])
			answers = answers[1:]
		}
		who := sitting(c)
		c.Decisions, c.Failed = c.Decisions[:len(c.Decisions):len(c.Decisions)], c.Failed[:len(c.Failed):len(c.Failed)]
		c.Questions, c.Blockers = c.Questions[:len(c.Questions):len(c.Questions)], c.Blockers[:len(c.Blockers):len(c.Blockers)]
		// A checkpoint edited by hand can have the update and not the line.
		c.carryReplacements()
		for _, k := range []EntryKind{KindDecision, KindDeadEnd, KindQuestion, KindProblem} {
			for _, text := range *c.list(k) {
				if IsPlaceholder(text) || (k == KindDeadEnd && !IsDeadEnd(text)) {
					continue
				}
				ref := RefOf(k, text)
				s := st.byRef[ref]
				if s == nil {
					s = &Standing{ID: entryID(ref), Ref: ref, Status: StatusNew, first: who,
						Accepted: k == KindDecision && accepted[ref.Key]}
					st.byRef[ref] = s
					st.byID[s.ID] = append(st.byID[s.ID], s)
					st.order = append(st.order, s)
				} else if len(s.Slugs) > 0 && s.Slugs[len(s.Slugs)-1] != c.Slug {
					st.hold(s, c, who, false)
				}
				s.Text = textmatch.Flatten(text)
				s.addSlug(c)
			}
		}
		for _, line := range c.Updates {
			st.outcomes[c.Slug] = append(st.outcomes[c.Slug], st.apply(line, c, who))
		}
		verbs := map[string]string{}
		for _, line := range c.Updates {
			if u, err := ParseUpdate(line); err == nil {
				verbs[u.ID] = u.Verb
			}
		}
		for _, line := range c.Words {
			q, ok := parseWords(line)
			if !ok {
				continue
			}
			s := st.ByID(q.ID)
			if s == nil {
				continue
			}
			switch verbs[q.ID] {
			case "", verbReplace: // the entry's own quote
				s.Said = q.Text
			case verbConfirm:
				// "yes, keep that" must not push out the rule it agrees with.
				if s.Said == "" {
					s.Said = q.Text
				}
			}
			// Said while closing an entry, or asking to, it is a reason
			// against the entry, which the page would show as one for it.
		}
	}
	for _, a := range answers {
		st.Answer(a)
	}
	for _, s := range st.order {
		if s.Status == StatusNew || s.Status == StatusConfirmed {
			s.Status = s.live()
		}
	}
	return st
}

// sitting tells one session from another. A host that names no conversation
// gets one per agent per day, because every checkpoint would otherwise count
// as a different session agreeing with itself.
func sitting(c Checkpoint) string {
	if c.HostSession != "" {
		return c.HostSession
	}
	return fmt.Sprintf("%s@%d", c.Agent, c.TS/86400)
}

func (s *Standing) addSlug(c Checkpoint) {
	s.Last = c.TS
	if len(s.Slugs) == 0 || s.Slugs[len(s.Slugs)-1] != c.Slug {
		s.Slugs = append(s.Slugs, c.Slug)
	}
}

// live is the status of an entry nobody has retired or disputed.
func (s *Standing) live() Status {
	switch {
	case s.Accepted:
		return StatusAccepted
	case len(s.Held) > 0:
		return StatusConfirmed
	}
	return StatusNew
}

func (s *Standing) reopen() {
	s.Status, s.Agent, s.At, s.Reason, s.Other, s.Instead, s.by, s.heldBy = s.live(), "", 0, "", "", "", "", ""
}

func (st Standings) apply(line string, c Checkpoint, who string) Outcome {
	u, err := ParseUpdate(line)
	if err != nil {
		return Outcome{Line: line, Problem: err.Error()}
	}
	named := st.byID[u.ID]
	switch {
	case len(named) == 0:
		return Outcome{Line: line, Problem: "no entry has this ID"}
	case len(named) > 1:
		return Outcome{Line: line, Problem: "more than one entry has this ID"}
	}
	s := named[0]
	out := Outcome{Line: line, Entry: s}
	if u.Suggests() {
		if s.Retired() {
			return Outcome{Line: line, Problem: "it is already " + string(s.Status) + ", so there is nothing to decide"}
		}
		s.Suggested, s.SuggestedBy, s.SuggestedWhy = strings.TrimPrefix(u.Verb, "suggest "), c.Agent, u.Text
		return out
	}
	var next *Standing
	if u.Verb == verbReplace {
		next = st.byRef[RefOf(s.Ref.Kind, u.Text)]
	}
	if u.Verb == verbReplace && next == nil {
		out.Entry, out.Problem = nil, "the new wording records nothing, so the old entry stands; `close` it if it no longer holds"
		return out
	}
	// Replaced with its own words is a confirm, whatever it was called.
	if u.Verb == verbConfirm || next == s {
		st.hold(s, c, who, true)
		s.addSlug(c)
		return out
	}
	if s.Accepted && (next == nil || !next.Accepted) {
		out.Problem = "the user accepted this one, so it stands until they say otherwise"
		if next == nil {
			s.dispute(c, u.Text, nil)
		} else {
			if was := st.ByID(s.Instead); was != nil && was != next && s.by == who && was.ownedBy(who) {
				was.retire(StatusReplaced, c, who, "", next)
			}
			s.dispute(c, u.Text, next)
			next.dispute(c, "", s)
			s.Instead = next.ID
		}
		s.by = who
		return out
	}
	was := st.ByID(s.Other)
	switch {
	case was == nil:
	case s.Status == StatusDisputed:
		switch {
		case was.Status != StatusDisputed || was.Other != s.ID:
		case next == nil || next == was:
			was.reopen()
		default:
			// The disagreement was never settled, only one side reworded.
			was.contend(next, c, who)
		}
	case s.Status == StatusReplaced && next != nil:
		// The end of the chain: what replaced it may itself be long replaced,
		// and must not be brought back to argue.
		was = st.Successor(s)
		if was == nil || was == next || (s.by == who && was.first != who) {
			// Nothing stands there, or this sitting had pointed at somebody
			// else's entry and changed its mind: that one holds on its own.
			break
		}
		was.contend(next, c, who)
	}
	if next != nil {
		s.retire(StatusReplaced, c, who, "", next)
	} else {
		s.retire(StatusClosed, c, who, u.Text, nil)
	}
	return out
}

// ownedBy is whether an entry is one sitting's alone, to take back without
// asking: it recorded it first, nobody else has said it since, and the user
// has not accepted it.
func (s *Standing) ownedBy(who string) bool {
	return s.first == who && len(s.Held) == 0 && !s.Accepted
}

// contend settles two entries that would both stand in the place of a third:
// a sitting's own earlier answer gives way to its later one, and anybody
// else's is a disagreement.
func (s *Standing) contend(next *Standing, c Checkpoint, who string) {
	if s.ownedBy(who) {
		s.retire(StatusReplaced, c, who, "", next)
		return
	}
	s.dispute(c, "", next)
	next.dispute(c, "", s)
	if s.Accepted {
		s.Instead, s.by = next.ID, who
	}
}

// ByID is the entry an ID names, nil when none does or more than one.
func (st Standings) ByID(id string) *Standing {
	if named := st.byID[id]; len(named) == 1 {
		return named[0]
	}
	return nil
}

func (s *Standing) retire(as Status, c Checkpoint, who, reason string, by *Standing) {
	if s.by == userSitting {
		// A session agreeing with the user's close does not take it over:
		// recording the entry again must still go back to the user.
		who = userSitting
	}
	s.Status, s.Agent, s.At, s.Reason, s.Other, s.by, s.heldBy = as, c.Agent, c.TS, reason, "", who, ""
	s.Instead = ""
	if by != nil {
		s.Other = by.ID
	}
}

func (s *Standing) dispute(c Checkpoint, reason string, with *Standing) {
	s.Status, s.Agent, s.At, s.Reason, s.Other = StatusDisputed, c.Agent, c.TS, reason, ""
	if with != nil {
		s.Other = with.ID
	}
}

// hold is a session saying an entry stands, by confirming it (asked) or by
// recording it again. For one another session retired that is a disagreement,
// and Logos does not pick the winner: both stay in view until one is closed
// or replaced. A session that goes back to what it replaced is saying so about
// the replacement too, or both would stand with nothing said.
func (st Standings) hold(s *Standing, c Checkpoint, who string, asked bool) {
	if who != s.first && !slices.Contains(s.Held, who) {
		s.Held = append(s.Held, who)
	}
	switch {
	case s.Retired() && s.by == who:
		now := st.Successor(s)
		shared := now != nil && st.answersForAnother(now, s)
		s.reopen()
		switch {
		case now == nil:
		case shared || recordedIn(*c.list(now.Ref.Kind), now.Ref):
			// Listed side by side, so it chose neither. Or the replacement stands
			// for another entry too, which would read as replaced by this one.
			now.dispute(c, "", s)
			s.dispute(c, "", now)
		default:
			now.contend(s, c, who)
		}
	case s.Retired():
		s.heldBy = who
		other := st.ByID(s.Other)
		s.Status = StatusDisputed
		if other != nil && !other.Retired() {
			other.dispute(c, "", s)
		}
	case s.Status == StatusDisputed && s.Other == "" && asked && who != s.heldBy && s.by != userSitting:
		s.reopen()
	}
}

// answersForAnother is whether now stands in the place of, or is disputed by,
// an entry other than s, those s was replaced through, and those replaced
// through s: going back to s answers for them too.
func (st Standings) answersForAnother(now, s *Standing) bool {
	through := st.chain(s, now)
	return slices.ContainsFunc(st.order, func(e *Standing) bool {
		return !through[e] && !st.chain(e, now)[s] && (e.Other == now.ID || st.Successor(e) == now)
	})
}

// chain is s and every entry its replacements lead to, as far as end: what end
// is itself disputed with is another matter.
func (st Standings) chain(s, end *Standing) map[*Standing]bool {
	out := map[*Standing]bool{end: true}
	for e := s; e != nil && !out[e]; e = st.ByID(e.Other) {
		out[e] = true
	}
	return out
}
