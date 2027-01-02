package session

import (
	"strings"
	"testing"
)

// day is a checkpoint by its own session on day n.
func day(n int, c Checkpoint) Checkpoint {
	c.TS = int64(n) * 86400
	c.Slug = "sessions/kestrel/_convos/c/" + string(rune('a'+n))
	if c.HostSession == "" {
		c.HostSession = "conv-" + string(rune('a'+n))
	}
	c.Agent = "codex"
	return c
}

func idIn(t *testing.T, kind EntryKind, text string, cps ...Checkpoint) string {
	t.Helper()
	s := StandingsOf(cps, nil).Of(RefOf(kind, text))
	if s == nil {
		t.Fatalf("no entry for %q", text)
	}
	return s.ID
}

func stands(t *testing.T, st Standings, kind EntryKind, text string, want Status) *Standing {
	t.Helper()
	s := st.Of(RefOf(kind, text))
	if s == nil {
		t.Fatalf("no entry for %q", text)
	}
	if s.Status != want {
		t.Fatalf("%q is %s, want %s (%s)", text, s.Status, want, st.Note(s))
	}
	return s
}

const (
	redis  = "Use Redis for the cache, because it is shared"
	memory = "Use an in-process cache, because one server is enough"
	disk   = "Use a disk cache, because memory ran out"
	why    = "Why does the importer drop rows?"
)

func TestReplacingADecisionRetiresItAndRecordsTheNewOne(t *testing.T) {
	first := day(1, Checkpoint{Decisions: []string{redis}})
	id := idIn(t, KindDecision, redis, first)
	st := StandingsOf([]Checkpoint{first, day(2, Checkpoint{Updates: []string{"replace " + id + ": " + memory}})}, nil)
	old := stands(t, st, KindDecision, redis, StatusReplaced)
	now := stands(t, st, KindDecision, memory, StatusNew)
	if st.Successor(old) != now {
		t.Errorf("successor of the replaced decision is %v", st.Successor(old))
	}
	if n := st.Note(old); !strings.Contains(n, now.ID) || !strings.Contains(n, "in-process") {
		t.Errorf("the note does not say what replaced it: %q", n)
	}
}

func TestTheSuccessorIsTheEndOfAChainOfReplacements(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}})
	b := day(2, Checkpoint{Updates: []string{"replace " + idIn(t, KindDecision, redis, a) + ": " + memory}})
	c := day(3, Checkpoint{Updates: []string{"replace " + idIn(t, KindDecision, memory, a, b) + ": " + disk}})
	st := StandingsOf([]Checkpoint{a, b, c}, nil)
	if s := st.Successor(st.Of(RefOf(KindDecision, redis))); s == nil || s.Text != disk {
		t.Errorf("successor = %+v, want %q", s, disk)
	}
}

func TestAnUnknownIDIsReportedAndTheOtherUpdatesStillCount(t *testing.T) {
	a := day(1, Checkpoint{Questions: []string{why}})
	b := day(2, Checkpoint{Updates: []string{
		"close q-000000: never existed",
		"nonsense",
		"close " + idIn(t, KindQuestion, why, a) + ": the header row was counted twice",
	}})
	st := StandingsOf([]Checkpoint{a, b}, nil)
	stands(t, st, KindQuestion, why, StatusClosed)
	got := st.Outcomes(b.Slug)
	if len(got) != 3 || got[0].Problem == "" || got[1].Problem == "" || got[2].Problem != "" {
		t.Errorf("outcomes = %+v", got)
	}
}

func TestAnotherSessionRecordingAClosedEntryAgainMakesItDisputed(t *testing.T) {
	a := day(1, Checkpoint{Questions: []string{why}})
	id := idIn(t, KindQuestion, why, a)
	b := day(2, Checkpoint{Updates: []string{"close " + id + ": fixed"}})
	st := StandingsOf([]Checkpoint{a, b, day(3, Checkpoint{Questions: []string{why}})}, nil)
	stands(t, st, KindQuestion, why, StatusDisputed)

	again := day(3, Checkpoint{Questions: []string{why}, HostSession: b.HostSession})
	st = StandingsOf([]Checkpoint{a, b, again}, nil)
	if s := st.Of(RefOf(KindQuestion, why)); s.Retired() || s.Status == StatusDisputed {
		t.Errorf("the session that closed it took that back, and it is %s", s.Status)
	}
}

func TestTwoReplacementsOfOneDecisionBySeparateSessionsAreBothDisputed(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}})
	id := idIn(t, KindDecision, redis, a)
	b := day(2, Checkpoint{Updates: []string{"replace " + id + ": " + memory}})
	c := day(3, Checkpoint{Updates: []string{"replace " + id + ": " + disk}})
	st := StandingsOf([]Checkpoint{a, b, c}, nil)
	stands(t, st, KindDecision, memory, StatusDisputed)
	stands(t, st, KindDecision, disk, StatusDisputed)

	// Replacing one side with the other settles it for both.
	d := day(4, Checkpoint{Updates: []string{"replace " + idIn(t, KindDecision, memory, a, b) + ": " + disk}})
	st = StandingsOf([]Checkpoint{a, b, c, d}, nil)
	stands(t, st, KindDecision, memory, StatusReplaced)
	if s := st.Of(RefOf(KindDecision, disk)); s.Retired() || s.Status == StatusDisputed {
		t.Errorf("the side that won is still %s: %s", s.Status, st.Note(s))
	}
}

func TestADecisionTheUserAcceptedIsNotTakenOutByAnUpdate(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}})
	id := idIn(t, KindDecision, redis, a)
	b := day(2, Checkpoint{Updates: []string{"replace " + id + ": " + memory}})
	st := StandingsOf([]Checkpoint{a, b}, map[string]bool{DecisionKey(redis): true})
	s := stands(t, st, KindDecision, redis, StatusDisputed)
	if s.Retired() || !s.Accepted || st.Outcomes(b.Slug)[0].Problem == "" {
		t.Errorf("accepted entry: %+v, outcome %+v", s, st.Outcomes(b.Slug))
	}
}

func TestPruneLeavesOutWhatWasSettledAndDoesNotTouchTheOriginal(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}, Questions: []string{why, "Which region?"}})
	b := day(2, Checkpoint{Updates: []string{"close " + idIn(t, KindQuestion, why, a) + ": fixed"}})
	got, out := StandingsOf([]Checkpoint{a, b}, nil).Prune(a)
	if len(out) != 1 || len(got.Questions) != 1 || got.Questions[0] != "Which region?" || len(got.Decisions) != 1 {
		t.Errorf("pruned = %+v, out = %v", got, out)
	}
	if len(a.Questions) != 2 {
		t.Error("the checkpoint passed in was edited")
	}
}

func TestACheckpointThatOnlyAnswersForEarlierEntriesIsNotWhereWorkStopped(t *testing.T) {
	only := Checkpoint{Task: "the cache", Updates: []string{"replace d-123456: " + memory}, Decisions: []string{memory}}
	if !only.OnlyUpdates() {
		t.Error("a replacement's own wording counted as new work")
	}
	for name, c := range map[string]Checkpoint{
		"a next step":        {Updates: only.Updates, Next: "ship it"},
		"its own decision":   {Updates: only.Updates, Decisions: []string{memory, disk}},
		"something verified": {Updates: only.Updates, Verified: []string{"go test"}},
		"no updates":         {Decisions: []string{memory}},
	} {
		if c.OnlyUpdates() {
			t.Errorf("a checkpoint with %s was called updates only", name)
		}
	}
}

const tiered = "Use a two-level cache, because reads are uneven"

func TestASessionThatChangesItsMindReplacesOnlyItsOwnReplacement(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}})
	id := idIn(t, KindDecision, redis, a)
	b := day(2, Checkpoint{Updates: []string{"replace " + id + ": " + memory}})
	again := day(4, Checkpoint{Updates: []string{"replace " + id + ": " + disk}, HostSession: b.HostSession})
	st := StandingsOf([]Checkpoint{a, b, again}, nil)
	stands(t, st, KindDecision, memory, StatusReplaced)
	stands(t, st, KindDecision, disk, StatusNew)

	// Somebody else has said it holds since, so it is no longer only its own.
	held := day(3, Checkpoint{Updates: []string{"confirm " + idIn(t, KindDecision, memory, a, b)}})
	st = StandingsOf([]Checkpoint{a, b, held, again}, nil)
	stands(t, st, KindDecision, memory, StatusDisputed)
	stands(t, st, KindDecision, disk, StatusDisputed)
}

func TestASessionThatChangesItsMindLeavesSomebodyElsesEntryAlone(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}})
	other := day(2, Checkpoint{Decisions: []string{disk}})
	id := idIn(t, KindDecision, redis, a)
	b := day(3, Checkpoint{Updates: []string{"replace " + id + ": " + disk}})
	again := day(4, Checkpoint{Updates: []string{"replace " + id + ": " + memory}, HostSession: b.HostSession})
	st := StandingsOf([]Checkpoint{a, other, b, again}, nil)
	if s := st.Of(RefOf(KindDecision, disk)); s.Retired() || s.Status == StatusDisputed {
		t.Errorf("the other session's decision is %s: %s", s.Status, st.Note(s))
	}
	stands(t, st, KindDecision, memory, StatusNew)
}

func TestReplacingALongReplacedDecisionArguesWithWhatStandsNow(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}})
	id := idIn(t, KindDecision, redis, a)
	b := day(2, Checkpoint{Updates: []string{"replace " + id + ": " + memory}})
	c := day(3, Checkpoint{Updates: []string{"replace " + idIn(t, KindDecision, memory, a, b) + ": " + disk}})
	d := day(4, Checkpoint{Updates: []string{"replace " + id + ": " + tiered}})
	st := StandingsOf([]Checkpoint{a, b, c, d}, nil)
	stands(t, st, KindDecision, memory, StatusReplaced)
	stands(t, st, KindDecision, disk, StatusDisputed)
	stands(t, st, KindDecision, tiered, StatusDisputed)
}

func TestRewordingOneSideOfADisputeDoesNotSettleIt(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}})
	id := idIn(t, KindDecision, redis, a)
	b := day(2, Checkpoint{Updates: []string{"replace " + id + ": " + memory}})
	c := day(3, Checkpoint{Updates: []string{"replace " + id + ": " + disk}})
	side := idIn(t, KindDecision, disk, a, b, c)

	reworded := day(4, Checkpoint{Updates: []string{"replace " + side + ": " + tiered}})
	st := StandingsOf([]Checkpoint{a, b, c, reworded}, nil)
	stands(t, st, KindDecision, disk, StatusReplaced)
	stands(t, st, KindDecision, memory, StatusDisputed)
	stands(t, st, KindDecision, tiered, StatusDisputed)

	// Dropping that side leaves nobody to disagree with the other.
	dropped := day(4, Checkpoint{Updates: []string{"close " + side + ": measured it, too slow"}})
	st = StandingsOf([]Checkpoint{a, b, c, dropped}, nil)
	stands(t, st, KindDecision, disk, StatusClosed)
	if s := st.Of(RefOf(KindDecision, memory)); s.Retired() || s.Status == StatusDisputed {
		t.Errorf("the side left standing is %s: %s", s.Status, st.Note(s))
	}
}

func TestReplacingWithAPlaceholderLeavesTheOldEntryStandingAndSaysSo(t *testing.T) {
	const tried = "caching the plan in memory, because it went stale"
	a := day(1, Checkpoint{Decisions: []string{redis}, Failed: []string{tried}})
	for _, u := range []struct {
		kind        EntryKind
		text, words string
	}{
		{KindDecision, redis, "none"},
		// Gets past the check on the line itself: only a dead end is read this way.
		{KindDeadEnd, tried, "Nothing ruled out; no code changed"},
	} {
		b := day(2, Checkpoint{Updates: []string{"replace " + idIn(t, u.kind, u.text, a) + ": " + u.words}})
		st := StandingsOf([]Checkpoint{a, b}, nil)
		stands(t, st, u.kind, u.text, StatusNew)
		if got := st.Outcomes(b.Slug); len(got) != 1 || got[0].Problem == "" || got[0].Entry != nil {
			t.Errorf("%s: outcomes = %+v", u.words, got)
		}
	}
}

// An ID an agent was shown has to keep naming the entry after the checkpoint
// that first recorded it is deleted, or an older one is imported.
func TestAnEntryKeepsItsIDWhicheverCheckpointRecordedItFirst(t *testing.T) {
	a, b := day(1, Checkpoint{Decisions: []string{redis}}), day(2, Checkpoint{Decisions: []string{redis}})
	if one, two := idIn(t, KindDecision, redis, a, b), idIn(t, KindDecision, redis, b); one != two {
		t.Errorf("the ID went from %s to %s when the first checkpoint was gone", one, two)
	}
}

func TestANumberedUpdateIsStillAnUpdate(t *testing.T) {
	for _, line := range []string{"1. confirm d-4f2a91", "12) confirm d-4f2a91", "- confirm d-4f2a91"} {
		if u, err := ParseUpdate(line); err != nil || u.Verb != verbConfirm || u.ID != "d-4f2a91" {
			t.Errorf("%q read as %+v (%v)", line, u, err)
		}
	}
}

// Agents copy their lists forward, so a sitting that replaced a decision and
// then lists it again must not leave both standing with nothing said.
func TestRecordingADecisionAgainAfterReplacingItNeverLeavesBothStanding(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}})
	b := day(2, Checkpoint{Updates: []string{"replace " + idIn(t, KindDecision, redis, a) + ": " + memory}})
	back := day(4, Checkpoint{Decisions: []string{redis}, HostSession: b.HostSession})

	// It went back to the first: its own replacement gives way.
	st := StandingsOf([]Checkpoint{a, b, back}, nil)
	old := stands(t, st, KindDecision, memory, StatusReplaced)
	if now := st.Of(RefOf(KindDecision, redis)); now.Retired() || now.Status == StatusDisputed || st.Successor(old) != now {
		t.Errorf("the decision it went back to is %s: %s", now.Status, st.Note(now))
	}

	// Somebody else holds the replacement by now, so it is a disagreement.
	held := day(3, Checkpoint{Updates: []string{"confirm " + idIn(t, KindDecision, memory, a, b)}})
	st = StandingsOf([]Checkpoint{a, b, held, back}, nil)
	stands(t, st, KindDecision, redis, StatusDisputed)
	stands(t, st, KindDecision, memory, StatusDisputed)

	// Listed side by side it chose neither.
	both := day(4, Checkpoint{Decisions: []string{redis, memory}, HostSession: b.HostSession})
	st = StandingsOf([]Checkpoint{a, b, both}, nil)
	stands(t, st, KindDecision, redis, StatusDisputed)
	stands(t, st, KindDecision, memory, StatusDisputed)
}

func TestGoingBackToOneOfTwoReplacedDecisionsDoesNotSettleTheOther(t *testing.T) {
	const files = "Keep sessions in files"
	a := day(1, Checkpoint{Decisions: []string{redis, files}})
	b := day(2, Checkpoint{Updates: []string{
		"replace " + idIn(t, KindDecision, redis, a) + ": " + memory,
		"replace " + idIn(t, KindDecision, files, a) + ": " + memory,
	}})
	back := day(3, Checkpoint{Decisions: []string{redis}, HostSession: b.HostSession})
	st := StandingsOf([]Checkpoint{a, b, back}, nil)
	stands(t, st, KindDecision, redis, StatusDisputed)
	stands(t, st, KindDecision, memory, StatusDisputed)
	if next := st.Successor(st.Of(RefOf(KindDecision, files))); next == nil || next.Text != memory {
		t.Errorf("the other decision now reads as replaced by %+v, which nobody said", next)
	}

	// Going back to both leaves nobody's answer out of view.
	back = day(3, Checkpoint{Decisions: []string{redis, files}, HostSession: b.HostSession})
	st = StandingsOf([]Checkpoint{a, b, back}, nil)
	for _, d := range []string{redis, files, memory} {
		stands(t, st, KindDecision, d, StatusDisputed)
	}
}

// What the decision itself had replaced is not another entry its replacement
// answers for.
func TestGoingBackToADecisionThatReplacedAnOlderOneIsNotADispute(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}})
	b := day(2, Checkpoint{Updates: []string{"replace " + idIn(t, KindDecision, redis, a) + ": " + memory}})
	c := day(3, Checkpoint{Updates: []string{"replace " + idIn(t, KindDecision, memory, a, b) + ": " + disk}})
	back := day(4, Checkpoint{Decisions: []string{memory}, HostSession: c.HostSession})
	st := StandingsOf([]Checkpoint{a, b, c, back}, nil)
	stands(t, st, KindDecision, disk, StatusReplaced)
	now := stands(t, st, KindDecision, memory, StatusConfirmed)
	if next := st.Successor(st.Of(RefOf(KindDecision, redis))); next != now {
		t.Errorf("the oldest decision reads as replaced by %+v", next)
	}
}
