package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// said is the user's answer about an entry on day n, after that day's
// checkpoint.
func said(n int, verdict, id, text string) Answer {
	return Answer{Verdict: verdict, ID: id, Text: text, TS: int64(n) * 86400}
}

func TestADecisionTheUserKeptIsOnlyDisputedByALaterSession(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}})
	id := idIn(t, KindDecision, redis, a)
	b := day(3, Checkpoint{Updates: []string{"close " + id + ": gone"}})
	st := StandingsOf([]Checkpoint{a, b}, nil, said(2, AnswerKept, id, redis))
	if s := stands(t, st, KindDecision, redis, StatusDisputed); !s.Accepted {
		t.Error("the user's answer is not on the entry")
	}
	// Kept again after that, the disagreement is over.
	st = StandingsOf([]Checkpoint{a, b}, nil, said(2, AnswerKept, id, redis), said(4, AnswerKept, id, redis))
	if s := st.Of(RefOf(KindDecision, redis)); s.Status == StatusDisputed || s.Retired() {
		t.Errorf("kept again and still %s", s.Status)
	}
}

func TestAnAnswerCountsFromWhenItWasGivenNotFromWhereItIsRead(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}})
	id := idIn(t, KindDecision, redis, a)
	b := day(3, Checkpoint{Decisions: []string{redis}})
	// Closed before the session that recorded it again: back to the user.
	s := stands(t, StandingsOf([]Checkpoint{a, b}, nil, said(2, AnswerClosed, id, redis)), KindDecision, redis, StatusDisputed)
	if s.Retired() {
		t.Error("a disputed entry is out of view")
	}
	// Closed in the same second as it: the answer was about what it said.
	stands(t, StandingsOf([]Checkpoint{a, b}, nil, said(3, AnswerClosed, id, redis)), KindDecision, redis, StatusClosed)
}

func TestASessionCannotReopenWhatTheUserClosedByConfirmingIt(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}})
	id := idIn(t, KindDecision, redis, a)
	b := day(3, Checkpoint{Updates: []string{"confirm " + id}})
	c := day(4, Checkpoint{Updates: []string{"confirm " + id}})
	st := StandingsOf([]Checkpoint{a, b, c}, nil, said(2, AnswerClosed, id, redis))
	s := stands(t, st, KindDecision, redis, StatusDisputed)
	if n := st.Note(s); !strings.Contains(n, "the user closed it") {
		t.Errorf("the note does not say the user closed it: %q", n)
	}
}

func TestASessionClosingWhatTheUserClosedDoesNotTakeTheCloseOver(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}})
	id := idIn(t, KindDecision, redis, a)
	b := day(3, Checkpoint{Updates: []string{"close " + id + ": gone"}})
	c := day(4, Checkpoint{HostSession: "conv-" + string(rune('a'+3)), Updates: []string{"confirm " + id}})
	stands(t, StandingsOf([]Checkpoint{a, b, c}, nil, said(2, AnswerClosed, id, redis)), KindDecision, redis, StatusDisputed)
}

func TestClosingOneSideOfADisagreementSettlesTheOther(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}})
	id := idIn(t, KindDecision, redis, a)
	b := day(2, Checkpoint{Updates: []string{"replace " + id + ": " + memory}})
	c := day(3, Checkpoint{Updates: []string{"replace " + id + ": " + disk}})
	st := StandingsOf([]Checkpoint{a, b, c}, nil)
	stands(t, st, KindDecision, memory, StatusDisputed)
	d := stands(t, st, KindDecision, disk, StatusDisputed)
	st = StandingsOf([]Checkpoint{a, b, c}, nil, said(4, AnswerClosed, d.ID, disk))
	stands(t, st, KindDecision, disk, StatusClosed)
	stands(t, st, KindDecision, memory, StatusNew)
}

func TestAQuestionTheUserKeptCanStillBeClosedByASession(t *testing.T) {
	a := day(1, Checkpoint{Questions: []string{why}})
	id := idIn(t, KindQuestion, why, a)
	keep := said(2, AnswerKept, id, why)
	if s := StandingsOf([]Checkpoint{a}, nil, keep).ByID(id); s.Status != StatusConfirmed {
		t.Errorf("kept by the user and still %s", s.Status)
	}
	b := day(3, Checkpoint{Updates: []string{"close " + id + ": the parser"}})
	stands(t, StandingsOf([]Checkpoint{a, b}, nil, keep), KindQuestion, why, StatusClosed)
}

func TestASuggestionChangesNothingButWhatTheUserIsShown(t *testing.T) {
	a := day(1, Checkpoint{Decisions: []string{redis}})
	id := idIn(t, KindDecision, redis, a)
	b := day(2, Checkpoint{Updates: []string{"suggest close " + id + ": the server is gone"}})
	st := StandingsOf([]Checkpoint{a, b}, nil)
	s := stands(t, st, KindDecision, redis, StatusNew)
	if s.Suggested != "close" || s.SuggestedBy != "codex" || s.SuggestedWhy != "the server is gone" || len(s.Held) != 0 {
		t.Errorf("suggestion = %+v", s)
	}
	if s := StandingsOf([]Checkpoint{a, b}, nil, said(3, AnswerKept, id, redis)).ByID(id); s.Suggested != "" {
		t.Error("the suggestion outlived the user's answer")
	}
}

func TestASuggestionWithoutItsReasonIsRefused(t *testing.T) {
	if _, err := ParseUpdate("suggest keep d-4f2a91"); err == nil || !strings.Contains(err.Error(), "suggest keep d-4f2a91: <reason>") {
		t.Errorf("err = %v", err)
	}
}

func TestTheUsersAnswersAreReadBackFromTheVaultAndLeaveStaleVerdictsAlone(t *testing.T) {
	vault := t.TempDir()
	a := day(1, Checkpoint{Decisions: []string{redis}, Questions: []string{why}})
	st := StandingsOf([]Checkpoint{a}, nil)
	dec, q := st.Of(RefOf(KindDecision, redis)), st.Of(RefOf(KindQuestion, why))
	if err := Retire(vault, "kestrel", "tried mmap"); err != nil {
		t.Fatal(err)
	}
	// Answered from a linked worktree: the answer is the project's.
	if _, err := RecordAnswer(vault, "kestrel/spike", AnswerClosed, dec); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordAnswer(vault, "kestrel", AnswerSkipped, q); err != nil {
		t.Fatal(err)
	}
	got, err := Answers(vault, "kestrel")
	if err != nil || len(got) != 2 || got[0].ID != dec.ID || got[0].Verdict != AnswerClosed || got[1].Verdict != AnswerSkipped {
		t.Fatalf("answers = %+v (%v)", got, err)
	}
	rev, err := Reviews(vault, "kestrel")
	if err != nil || len(rev) != 1 {
		t.Errorf("stale verdicts = %v (%v), want the one retired ruling", rev, err)
	}
}

func TestAnAnswerIsNeverDatedBeforeTheCheckpointItIsAbout(t *testing.T) {
	ahead := time.Now().AddDate(0, 0, 40).Unix()
	c := Checkpoint{Decisions: []string{redis}, TS: ahead, Slug: "s/a", HostSession: "conv-a"}
	s := StandingsOf([]Checkpoint{c}, nil).Of(RefOf(KindDecision, redis))
	a, err := RecordAnswer(t.TempDir(), "kestrel", AnswerClosed, s)
	if err != nil {
		t.Fatal(err)
	}
	stands(t, StandingsOf([]Checkpoint{c}, nil, a), KindDecision, redis, StatusClosed)
}

func TestMergedAnswersKeepTheOrderTheyWereGivenIn(t *testing.T) {
	dir := t.TempDir()
	dst, src := filepath.Join(dir, "a.md"), filepath.Join(dir, "b.md")
	os.WriteFile(dst, []byte("# Answers\n\n- 2026-12-03T00:00:00Z closed d-4f2a91: x\n"), 0o600)
	os.WriteFile(src, []byte("# Answers\n\n- 2026-12-01T00:00:00Z kept d-4f2a91: x\n"), 0o600)
	if err := MergeReviewed(dst, src); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(dst)
	want := "# Answers\n\n- 2026-12-01T00:00:00Z kept d-4f2a91: x\n- 2026-12-03T00:00:00Z closed d-4f2a91: x\n"
	if string(b) != want {
		t.Errorf("merged:\n%s", b)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Error("the merged file is still there")
	}
}
