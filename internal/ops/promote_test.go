package ops

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Coder8124/logos/internal/entries"
	"github.com/Coder8124/logos/internal/memory"
	"github.com/Coder8124/logos/internal/session"
)

const cookieDecision = "Sessions use signed cookies, not JWTs, because we need server-side revocation"

// checkpoints commits one checkpoint per list of decisions, oldest first, a
// minute apart and all in the past, so a memory stored after them is newer.
// Each is a session of its own.
func checkpoints(t *testing.T, db *sql.DB, vault string, decisions ...[]string) {
	t.Helper()
	checkpointsFrom(t, db, vault, time.Now().Add(-time.Hour), decisions...)
}

func checkpointsFrom(t *testing.T, db *sql.DB, vault string, start time.Time, decisions ...[]string) {
	t.Helper()
	if err := session.Init(db); err != nil {
		t.Fatal(err)
	}
	for i, ds := range decisions {
		c := &session.Checkpoint{Project: "kestrel", Agent: "claude-code", Decisions: ds,
			HostSession: fmt.Sprintf("conv-%d-%d", start.Unix(), i),
			TS:          start.Add(time.Duration(i) * time.Minute).Unix()}
		if err := session.Commit(db, vault, c); err != nil {
			t.Fatal(err)
		}
	}
}

func onlyPending(t *testing.T, db *sql.DB) memory.Memory {
	t.Helper()
	ms, err := memory.Pending(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 1 {
		t.Fatalf("%d proposals queued, want 1: %+v", len(ms), ms)
	}
	return ms[0]
}

func TestADecisionTwoLaterSessionsRecordedIsProposedAsProjectMemoryCitingEveryCheckpoint(t *testing.T) {
	db, vault := reviewVault(t, false)
	checkpoints(t, db, vault,
		[]string{cookieDecision},
		[]string{cookieDecision + ".", "Deploys go through staging first"},
		[]string{"sessions use signed cookies,  not JWTs, because we need server-side revocation"},
	)
	got, err := PromoteDecisions(db, vault, "kestrel")
	if err != nil {
		t.Fatal(err)
	}
	if got.Proposed != 1 {
		t.Fatalf("proposed %d, want the one decision that held", got.Proposed)
	}
	m := onlyPending(t, db)
	if m.Kind != memory.Context || m.Project != "kestrel" || m.Source != memory.SourceCheckpoints {
		t.Errorf("proposal is %s/%s/%s, want context/kestrel/%s", m.Kind, m.Project, m.Source, memory.SourceCheckpoints)
	}
	if !strings.HasPrefix(m.Text, "Decision: ") {
		t.Errorf("proposal %q is not worded as the review switch recognises a decision", m.Text)
	}
	if n := strings.Count(m.Turn, "sessions/kestrel/"); n != 3 {
		t.Errorf("proposal cites %d checkpoints, want 3: %q", n, m.Turn)
	}
	if say := PromotionReceipt(got); !strings.Contains(say, "1 decision that later sessions confirmed") {
		t.Errorf("the pass does not announce itself: %q", say)
	}
}

func TestADecisionOnlyOneLaterSessionRecordedIsNotProposed(t *testing.T) {
	db, vault := reviewVault(t, false)
	checkpoints(t, db, vault, []string{cookieDecision}, []string{cookieDecision})
	got, err := PromoteDecisions(db, vault, "kestrel")
	if err != nil || got.Proposed != 0 {
		t.Fatalf("proposed %d (%v), want none before the decision has held", got.Proposed, err)
	}
}

func TestADecisionALaterCheckpointReversedIsNotProposed(t *testing.T) {
	db, vault := reviewVault(t, false)
	checkpoints(t, db, vault,
		[]string{cookieDecision}, []string{cookieDecision}, []string{cookieDecision},
		[]string{"Sessions move to JWTs; signed cookies are dropped because revocation is handled by a denylist"},
	)
	got, err := PromoteDecisions(db, vault, "kestrel")
	if err != nil || got.Proposed != 0 {
		t.Fatalf("proposed %d (%v), want none: the project decided the other way since", got.Proposed, err)
	}
}

// The proposal is the queue file's and the decision's checkpoints are
// markdown; the index is a cache. A rebuild must neither lose the proposal
// nor make the next checkpoint propose it a second time.
func TestAProposedDecisionSurvivesDeletingTheIndexAndIsNotProposedAgain(t *testing.T) {
	db, vault := reviewVault(t, false)
	checkpoints(t, db, vault, []string{cookieDecision}, []string{cookieDecision}, []string{cookieDecision})
	if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
		t.Fatal(err)
	}

	wiped := openIndexAt(t, vault)
	if _, _, err := memory.Import(wiped, nil, "", vault); err != nil {
		t.Fatal(err)
	}
	if _, err := memory.ImportLog(wiped, vault); err != nil {
		t.Fatal(err)
	}
	if _, _, err := memory.ImportPending(wiped, vault); err != nil {
		t.Fatal(err)
	}
	m := onlyPending(t, wiped)
	if strings.Count(m.Turn, "sessions/kestrel/") != 3 {
		t.Errorf("the rebuilt proposal lost its citations: %q", m.Turn)
	}
	got, err := PromoteDecisions(wiped, vault, "kestrel")
	if err != nil || got.Proposed != 0 {
		t.Fatalf("proposed %d again after the rebuild (%v)", got.Proposed, err)
	}
	onlyPending(t, wiped)
}

func TestARejectedPromotionIsNotProposedAgain(t *testing.T) {
	db, vault := reviewVault(t, false)
	checkpoints(t, db, vault, []string{cookieDecision}, []string{cookieDecision}, []string{cookieDecision})
	if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
		t.Fatal(err)
	}
	if err := memory.Reject(db, onlyPending(t, db).ID); err != nil {
		t.Fatal(err)
	}
	checkpointsFrom(t, db, vault, time.Now().Add(-30*time.Minute),
		[]string{cookieDecision + "."}, []string{cookieDecision + "."}, []string{cookieDecision + "."})
	got, err := PromoteDecisions(db, vault, "kestrel")
	if err != nil || got.Proposed != 0 {
		t.Fatalf("proposed %d (%v) after the user rejected it, reworded with a full stop", got.Proposed, err)
	}
}

func TestTheReviewSwitchAcceptsAPromotionWhileItsCheckpointsAreThere(t *testing.T) {
	db, vault := reviewVault(t, true)
	checkpoints(t, db, vault, []string{cookieDecision}, []string{cookieDecision}, []string{cookieDecision})
	if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
		t.Fatal(err)
	}
	n, err := AutoReview(db, vault, time.Now())
	if err != nil || n != 1 {
		t.Fatalf("the review switch accepted %d (%v), want the promotion", n, err)
	}

	// The queue file is editable, so what a proposal cites is checked, not
	// trusted: a checkpoint that is not there, a path out of the sessions
	// directory, and a citation on a proposal checkpoints did not make.
	slug := strings.Split(strings.TrimPrefix(onlyAccepted(t, db).Turn, checkpointsRef), ",")[0]
	for _, c := range []struct{ text, source, turn string }{
		{"Decision: deploys freeze on Fridays", memory.SourceCheckpoints, checkpointsRef + "sessions/kestrel/no-such-checkpoint"},
		{"Decision: the queue is drained nightly", memory.SourceCheckpoints, checkpointsRef + "../../etc/passwd"},
		{"Decision: logs rotate weekly", "mcp", checkpointsRef + slug},
	} {
		m := memory.Memory{Text: c.text, Kind: memory.Context, Project: "kestrel", Source: c.source, Quarantined: true, Turn: c.turn}
		if _, err := memory.Store(db, nil, "", &m); err != nil {
			t.Fatal(err)
		}
		if n, _ := AutoReview(db, vault, time.Now()); n != 0 {
			t.Errorf("accepted %q citing %q from source %s", c.text, c.turn, c.source)
		}
	}
}

// onlyAccepted is the one standing checkpoints-sourced memory in kestrel.
func onlyAccepted(t *testing.T, db *sql.DB) memory.Memory {
	t.Helper()
	mems, err := memory.AllInProject(db, "kestrel")
	if err != nil {
		t.Fatal(err)
	}
	var out []memory.Memory
	for _, m := range mems {
		if m.Source == memory.SourceCheckpoints && !m.Quarantined {
			out = append(out, m)
		}
	}
	if len(out) != 1 {
		t.Fatalf("%d promoted memories standing, want 1: %+v", len(out), out)
	}
	return out[0]
}

const jwtReversal = "Sessions move to JWTs; signed cookies are dropped because revocation is handled by a denylist"

// Wording alone never takes a memory the user accepted out of recall: a later
// decision worded like it is as often a neighbour as a reversal, and only a
// session naming the old one says which.
func TestAnAcceptedDecisionIsNotReplacedByALaterOneOnlyWordedLikeIt(t *testing.T) {
	db, vault := reviewVault(t, false)
	checkpoints(t, db, vault, []string{cookieDecision}, []string{cookieDecision}, []string{cookieDecision})
	if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
		t.Fatal(err)
	}
	if err := memory.Accept(db, onlyPending(t, db).ID); err != nil {
		t.Fatal(err)
	}
	checkpointsFrom(t, db, vault, time.Now().Add(-30*time.Minute), []string{jwtReversal}, []string{jwtReversal}, []string{jwtReversal})
	if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Proposed != 1 {
		t.Fatalf("a later decision that held did %+v (%v), want it proposed", got, err)
	}
	if err := memory.Accept(db, onlyPending(t, db).ID); err != nil {
		t.Fatal(err)
	}

	got, err := PromoteDecisions(db, vault, "kestrel")
	if err != nil || got.Superseded != 0 {
		t.Fatalf("superseded %d (%v) by similar wording, want both standing", got.Superseded, err)
	}
	if standing := standingDecisions(t, db); len(standing) != 2 {
		t.Errorf("standing are %q, want both decisions", standing)
	}
}

// standingDecisions is the accepted project memory that came from checkpoints.
func standingDecisions(t *testing.T, db *sql.DB) []string {
	t.Helper()
	mems, err := memory.AllInProject(db, "kestrel")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range mems {
		if m.Source == memory.SourceCheckpoints && !m.Quarantined {
			out = append(out, m.Text)
		}
	}
	return out
}

// Two decisions on one subject that agents copy forward together are both
// standing; neither is a reversal of the other.
func TestTwoRelatedDecisionsRecordedTogetherDoNotSupersedeEachOther(t *testing.T) {
	db, vault := reviewVault(t, false)
	both := []string{cookieDecision, "Session cookies are signed with a key rotated monthly, because revocation alone does not cover a leaked key"}
	checkpoints(t, db, vault, both, both, both)
	got, err := PromoteDecisions(db, vault, "kestrel")
	if err != nil || got.Proposed != 2 {
		t.Fatalf("proposed %d (%v), want both", got.Proposed, err)
	}
	ms, err := memory.Pending(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if err := memory.Accept(db, m.ID); err != nil {
			t.Fatal(err)
		}
	}
	checkpointsFrom(t, db, vault, time.Now().Add(-30*time.Minute), both)
	if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Superseded != 0 {
		t.Fatalf("superseded %d (%v) between two decisions that stand together", got.Superseded, err)
	}
}

// A decision replaced and then put back by name, before and after the pass
// that carries out the first replacement.
func TestAReinstatedDecisionSupersedesTheOneThatReplacedIt(t *testing.T) {
	for _, between := range []bool{false, true} {
		db, vault := reviewVault(t, false)
		start := time.Now().Add(-2 * time.Hour)
		promote := func() {
			t.Helper()
			if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
				t.Fatal(err)
			}
		}
		for m, conv := range []string{"conv-1", "conv-1b", "conv-1c"} {
			sittingAt(t, db, vault, start, conv, m, cookieDecision)
		}
		promote()
		if err := memory.Accept(db, onlyPending(t, db).ID); err != nil {
			t.Fatal(err)
		}
		saying(t, db, vault, "conv-2", start.Add(30*time.Minute), "replace "+idOf(t, db, vault, cookieDecision)+": "+jwtReversal)
		promote()
		if err := memory.Accept(db, onlyPending(t, db).ID); err != nil {
			t.Fatal(err)
		}
		if between {
			promote()
		}
		saying(t, db, vault, "conv-3", start.Add(time.Hour), "replace "+idOf(t, db, vault, jwtReversal)+": "+cookieDecision)
		promote()
		pend, err := memory.Pending(db)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range pend {
			if err := memory.Accept(db, m.ID); err != nil {
				t.Fatal(err)
			}
		}
		promote()
		if s := standingDecisions(t, db); len(s) != 1 || !strings.Contains(s[0], cookieDecision) {
			t.Errorf("pass in between %v: standing are %q, want only the reinstated decision", between, s)
		}
	}
}

// Remember is somebody saying it now, so words replaced earlier are saved.
func TestRememberingWordsThatWereReplacedSavesThem(t *testing.T) {
	db, _ := reviewVault(t, false)
	const was = "Staging runs on port 8080"
	say := func() RememberResult {
		t.Helper()
		res, err := Remember(db, RememberRequest{Memory: memory.Memory{Text: was, Kind: memory.Fact, Source: "manual"}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := say()
	if _, err := memory.Correct(db, nil, "", first.Receipt.ID, &memory.Memory{Text: "Staging runs on port 9090", Source: "manual"}); err != nil {
		t.Fatal(err)
	}
	if res := say(); !res.Receipt.Created() {
		t.Errorf("saying it again did %+v, want it saved", res.Receipt)
	}
}

// Asked once: a reinstatement waiting for the user is not queued again, and one
// they turned down does not come back.
func TestAReinstatedDecisionIsProposedOnceAndNotAfterTheUserTurnsItDown(t *testing.T) {
	db, vault := reviewVault(t, false)
	start := time.Now().Add(-2 * time.Hour)
	promote := func(want int, when string) {
		t.Helper()
		if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Proposed != want {
			t.Fatalf("%s: proposed %d (%v), want %d", when, got.Proposed, err, want)
		}
	}
	for m, conv := range []string{"conv-1", "conv-1b", "conv-1c"} {
		sittingAt(t, db, vault, start, conv, m, cookieDecision)
	}
	promote(1, "held")
	if err := memory.Accept(db, onlyPending(t, db).ID); err != nil {
		t.Fatal(err)
	}
	saying(t, db, vault, "conv-2", start.Add(30*time.Minute), "replace "+idOf(t, db, vault, cookieDecision)+": "+jwtReversal)
	promote(1, "replaced")
	if err := memory.Accept(db, onlyPending(t, db).ID); err != nil {
		t.Fatal(err)
	}
	promote(0, "replacement carried out")
	saying(t, db, vault, "conv-3", start.Add(time.Hour), "replace "+idOf(t, db, vault, jwtReversal)+": "+cookieDecision)
	promote(1, "put back")
	promote(0, "still waiting")
	if err := memory.Reject(db, onlyPending(t, db).ID); err != nil {
		t.Fatal(err)
	}
	promote(0, "turned down")
}

// "None this session" copied forward under Decisions is not proposed as one.
func TestAPlaceholderDecisionIsNeverProposed(t *testing.T) {
	db, vault := reviewVault(t, false)
	none := []string{"None this session"}
	checkpoints(t, db, vault, none, none, none)
	if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Proposed != 0 {
		t.Errorf("proposed %d (%v) from a placeholder", got.Proposed, err)
	}
}

// Superseding compares a decision only with those sharing a word stem with
// it, so a long history of unrelated decisions costs nothing per pair.
func TestOnlyDecisionsSharingAWordAreComparedForAReversal(t *testing.T) {
	var hist []session.Checkpoint
	words := []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel", "india", "juliet"}
	for i, a := range words {
		for j, b := range words {
			hist = append(hist, session.Checkpoint{Slug: fmt.Sprintf("s/%d-%d", i, j), TS: int64(i*100 + j),
				Decisions: []string{fmt.Sprintf("Use %s%d with %s%d", a, i, b, j)}})
		}
	}
	hist = append(hist,
		session.Checkpoint{Slug: "s/cookie", TS: 2000, Decisions: []string{cookieDecision}},
		session.Checkpoint{Slug: "s/jwt", TS: 2001, Decisions: []string{jwtReversal}})
	_, _, byKey := heldIn(hist, session.StandingsOf(hist, nil))
	ix := newAkinIndex(byKey)
	got := ix.candidates(byKey[session.DecisionKey(cookieDecision)])
	if len(got) != 1 || got[0].key != session.DecisionKey(jwtReversal) {
		var texts []string
		for _, h := range got {
			texts = append(texts, h.text)
		}
		t.Errorf("a decision is compared with %d others, want only the one sharing its words: %q", len(got), texts)
	}
}

// sittingAt files one checkpoint of decision at start+minute, in the host
// conversation host.
func sittingAt(t *testing.T, db *sql.DB, vault string, start time.Time, host string, minute int, decision string) {
	t.Helper()
	if err := session.Init(db); err != nil {
		t.Fatal(err)
	}
	c := &session.Checkpoint{Project: "kestrel", Agent: "claude-code", HostSession: host, Decisions: []string{decision},
		TS: start.Add(time.Duration(minute) * time.Minute).Unix()}
	if err := session.Commit(db, vault, c); err != nil {
		t.Fatal(err)
	}
}

// Two conversations running side by side each copy their own decision
// forward, and their checkpoints interleave in time. Neither saw the other's
// decision, so neither reversed it: correcting one into the other folded a
// standing decision away because its last checkpoint happened to land first.
func TestDecisionsFromTwoInterleavedConversationsNeverCorrectEachOther(t *testing.T) {
	db, vault := reviewVault(t, false)
	start := time.Now().Add(-2 * time.Hour)
	for m, conv := range []string{"conv-1", "conv-1b", "conv-1c"} {
		sittingAt(t, db, vault, start, conv, m, cookieDecision)
	}
	if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
		t.Fatal(err)
	}
	if err := memory.Accept(db, onlyPending(t, db).ID); err != nil {
		t.Fatal(err)
	}
	sittingAt(t, db, vault, start, "conv-2", 3, jwtReversal)
	sittingAt(t, db, vault, start, "conv-2b", 4, jwtReversal)
	sittingAt(t, db, vault, start, "conv-2c", 5, jwtReversal)
	sittingAt(t, db, vault, start, "conv-1", 6, cookieDecision)
	sittingAt(t, db, vault, start, "conv-2", 7, jwtReversal)
	if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
		t.Fatal(err)
	}
	if err := memory.Accept(db, onlyPending(t, db).ID); err != nil {
		t.Fatal(err)
	}
	if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Superseded != 0 {
		t.Errorf("superseded %d (%v) between two conversations that never saw each other's decision", got.Superseded, err)
	}
	mems, err := memory.AllInProject(db, "kestrel")
	if err != nil {
		t.Fatal(err)
	}
	standing := 0
	for _, m := range mems {
		if m.Source == memory.SourceCheckpoints && !m.Quarantined {
			standing++
		}
	}
	if standing != 2 {
		t.Errorf("%d promoted decisions stand, want both: %+v", standing, mems)
	}
}

// One session copying its own decision forward agrees with itself.
func TestADecisionOneSessionRecordedThreeTimesIsNotProposed(t *testing.T) {
	db, vault := reviewVault(t, false)
	for m := range 3 {
		sittingAt(t, db, vault, time.Now().Add(-time.Hour), "conv-1", m, cookieDecision)
	}
	if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Proposed != 0 {
		t.Fatalf("proposed %d (%v) on one session's word", got.Proposed, err)
	}
}

// saying files a checkpoint of nothing but updates, from a session of its own.
func saying(t *testing.T, db *sql.DB, vault, host string, at time.Time, updates ...string) {
	t.Helper()
	c := &session.Checkpoint{Project: "kestrel", Agent: "codex", HostSession: host, Updates: updates, TS: at.Unix()}
	if err := session.Commit(db, vault, c); err != nil {
		t.Fatal(err)
	}
}

func idOf(t *testing.T, db *sql.DB, vault, decision string) string {
	t.Helper()
	st, err := entries.Standings(db, vault, "kestrel")
	if err != nil {
		t.Fatal(err)
	}
	s := st.Of(session.RefOf(session.KindDecision, decision))
	if s == nil {
		t.Fatalf("no entry for %q", decision)
	}
	return s.ID
}

func TestADecisionTwoSessionsConfirmedByIDIsProposed(t *testing.T) {
	db, vault := reviewVault(t, false)
	start := time.Now().Add(-time.Hour)
	sittingAt(t, db, vault, start, "conv-1", 0, cookieDecision)
	id := idOf(t, db, vault, cookieDecision)
	saying(t, db, vault, "conv-2", start.Add(5*time.Minute), "confirm "+id)
	if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Proposed != 0 {
		t.Fatalf("proposed %d (%v) after one confirmation, want none", got.Proposed, err)
	}
	saying(t, db, vault, "conv-3", start.Add(10*time.Minute), "confirm "+id)
	if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Proposed != 1 {
		t.Fatalf("proposed %d (%v) after two confirmations, want the decision", got.Proposed, err)
	}
	if m := onlyPending(t, db); strings.Count(m.Turn, "sessions/kestrel/") != 3 {
		t.Errorf("the proposal cites %q, want the decision and both confirmations", m.Turn)
	}
}

// The user said yes to the old decision, so an agent's replacement asks them
// rather than waiting to hold, and the old one stands until they answer.
func TestReplacingADecisionTheUserAcceptedIsProposedAndTakesEffectOnlyOnTheirYes(t *testing.T) {
	db, vault := reviewVault(t, false)
	checkpoints(t, db, vault, []string{cookieDecision}, []string{cookieDecision}, []string{cookieDecision})
	if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
		t.Fatal(err)
	}
	if err := memory.Accept(db, onlyPending(t, db).ID); err != nil {
		t.Fatal(err)
	}
	old := onlyAccepted(t, db)
	saying(t, db, vault, "conv-9", time.Now().Add(-time.Minute), "replace "+idOf(t, db, vault, cookieDecision)+": "+jwtReversal)
	got, err := PromoteDecisions(db, vault, "kestrel")
	if err != nil || got.Proposed != 1 || got.Superseded != 0 {
		t.Fatalf("a replacement did %+v (%v), want it proposed and nothing superseded", got, err)
	}

	// The review switch letting it in is not the user agreeing.
	next := onlyPending(t, db)
	if err := memory.AcceptAuto(db, next.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Superseded != 0 {
		t.Fatalf("the review switch superseded %d (%v) the user had accepted", got.Superseded, err)
	}
	if err := memory.UndoAuto(db, next.ID); err != nil {
		t.Fatal(err)
	}
	if err := memory.Accept(db, next.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Superseded != 1 {
		t.Fatalf("superseded %d (%v) once the user agreed, want the old decision", got.Superseded, err)
	}
	m := onlyAccepted(t, db)
	var link string
	if err := db.QueryRow("SELECT supersedes FROM memories WHERE id = ?", m.ID).Scan(&link); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.Text, "move to JWTs") || link != old.Uid {
		t.Errorf("standing is %q superseding %q, want the replacement superseding %q", m.Text, link, old.Uid)
	}
	if got, _ := PromoteDecisions(db, vault, "kestrel"); got.Superseded != 0 {
		t.Errorf("a second pass superseded %d more", got.Superseded)
	}
}

// What the review switch accepted nobody has said yes to, so an agent may
// replace it, and the memory follows once the replacement is let in too.
func TestReplacingADecisionTheReviewSwitchAcceptedNeedsNoUser(t *testing.T) {
	db, vault := reviewVault(t, true)
	checkpoints(t, db, vault, []string{cookieDecision}, []string{cookieDecision}, []string{cookieDecision})
	for _, step := range []func(){
		func() {},
		func() {
			saying(t, db, vault, "conv-9", time.Now().Add(-time.Minute), "replace "+idOf(t, db, vault, cookieDecision)+": "+jwtReversal)
		},
	} {
		step()
		if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Proposed != 1 {
			t.Fatalf("proposed %d (%v), want 1", got.Proposed, err)
		}
		if n, err := AutoReview(db, vault, time.Now()); err != nil || n != 1 {
			t.Fatalf("the review switch accepted %d (%v), want 1", n, err)
		}
	}
	if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Superseded != 1 {
		t.Fatalf("superseded %d (%v), want the replaced decision", got.Superseded, err)
	}
	if m := onlyAccepted(t, db); !strings.Contains(m.Text, "move to JWTs") {
		t.Errorf("standing is %q, want the replacement", m.Text)
	}
}

// A replacement the user accepted and then reworded is still the replacement:
// its old wording is not proposed again, and the decision it replaced goes.
func TestAReplacementTheUserRewordedStillReplaces(t *testing.T) {
	const once, twice = "Sign in with JWT held for an hour", "Sign in with JWT held for ten minutes"
	for _, rebuilt := range []bool{false, true} {
		db, vault := reviewVault(t, false)
		start := time.Now().Add(-2 * time.Hour)
		promote := func(want int) Promotion {
			t.Helper()
			p, err := PromoteDecisions(db, vault, "kestrel")
			if err != nil || p.Proposed != want {
				t.Fatalf("rebuilt %v: %+v (%v), want %d proposed", rebuilt, p, err, want)
			}
			return p
		}
		for m, conv := range []string{"conv-1", "conv-1b", "conv-1c"} {
			sittingAt(t, db, vault, start, conv, m, cookieDecision)
		}
		promote(1)
		if err := memory.Accept(db, onlyPending(t, db).ID); err != nil {
			t.Fatal(err)
		}
		saying(t, db, vault, "conv-2", start.Add(30*time.Minute), "replace "+idOf(t, db, vault, cookieDecision)+": "+jwtReversal)
		promote(1)
		id := onlyPending(t, db).ID
		if err := memory.Accept(db, id); err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{once, twice} {
			c, err := memory.Correct(db, nil, "", id, &memory.Memory{Text: text, Source: "manual"})
			if err != nil {
				t.Fatal(err)
			}
			id = c.ID
		}
		if rebuilt {
			db = openIndexAt(t, vault)
			if _, _, err := memory.Import(db, nil, "", vault); err != nil {
				t.Fatal(err)
			}
			if _, err := memory.ImportLog(db, vault); err != nil {
				t.Fatal(err)
			}
		}
		if p := promote(0); p.Superseded != 1 {
			t.Errorf("rebuilt %v: superseded %d, want the replaced decision", rebuilt, p.Superseded)
		}
		promote(0)
		all, err := memory.All(db)
		if err != nil {
			t.Fatal(err)
		}
		if len(all) != 1 || all[0].Text != twice {
			t.Errorf("rebuilt %v: standing are %+v, want only the user's wording", rebuilt, all)
		}
	}
}

// A replacement only the review switch let in does not become the user's by
// being reworded: an agent can reword one too.
func TestARewordedReplacementNobodyAcceptedLeavesTheAcceptedDecision(t *testing.T) {
	db, vault := reviewVault(t, false)
	start := time.Now().Add(-2 * time.Hour)
	for m, conv := range []string{"conv-1", "conv-1b", "conv-1c"} {
		sittingAt(t, db, vault, start, conv, m, cookieDecision)
	}
	if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
		t.Fatal(err)
	}
	if err := memory.Accept(db, onlyPending(t, db).ID); err != nil {
		t.Fatal(err)
	}
	saying(t, db, vault, "conv-2", start.Add(30*time.Minute), "replace "+idOf(t, db, vault, cookieDecision)+": "+jwtReversal)
	if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
		t.Fatal(err)
	}
	id := onlyPending(t, db).ID
	if err := memory.AcceptAuto(db, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := memory.Correct(db, nil, "", id, &memory.Memory{Text: "Sign in with JWT held for an hour", Source: "manual"}); err != nil {
		t.Fatal(err)
	}
	p, err := PromoteDecisions(db, vault, "kestrel")
	if err != nil || p.Superseded != 0 || p.Proposed != 0 {
		t.Errorf("%+v (%v), want nothing proposed or superseded", p, err)
	}
}

// An answer put back is not its old replacement reworded, whatever became of
// that replacement since: closed, its memory forgotten, or itself replaced.
func TestADecisionPutBackIsProposedWhenWhatReplacedItIsGone(t *testing.T) {
	const other = "Session state is kept in the browser, because the server has no disk"
	for _, since := range []string{"closed", "forgotten", "replaced"} {
		db, vault := reviewVault(t, true)
		start := time.Now().Add(-2 * time.Hour)
		promote := func(want int, when string) {
			t.Helper()
			p, err := PromoteDecisions(db, vault, "kestrel")
			if err != nil || p.Proposed != want {
				t.Fatalf("%s, %s: %+v (%v), want %d proposed", since, when, p, err, want)
			}
			if _, err := AutoReview(db, vault, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		for m, conv := range []string{"conv-1", "conv-1b", "conv-1c"} {
			sittingAt(t, db, vault, start, conv, m, cookieDecision)
		}
		promote(1, "held")
		for m, conv := range []string{"conv-2", "conv-2b", "conv-2c"} {
			sittingAt(t, db, vault, start, conv, 10+m, other)
		}
		promote(1, "the other held")
		saying(t, db, vault, "conv-3", start.Add(30*time.Minute), "replace "+idOf(t, db, vault, cookieDecision)+": "+jwtReversal)
		promote(1, "replaced")
		promote(0, "replacement carried out")
		switch since {
		case "closed":
			saying(t, db, vault, "conv-4", start.Add(40*time.Minute), "close "+idOf(t, db, vault, jwtReversal)+": dropped")
		case "replaced":
			saying(t, db, vault, "conv-4", start.Add(40*time.Minute), "replace "+idOf(t, db, vault, jwtReversal)+": Sign in with passkeys, because tokens leaked")
			promote(1, "replaced again")
			promote(0, "the second replacement carried out")
		case "forgotten":
			mems, err := memory.AllInProject(db, "kestrel")
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range mems {
				if m.Text == jwtReversal {
					if err := memory.Forget(db, m.ID); err != nil {
						t.Fatal(err)
					}
				}
			}
			saying(t, db, vault, "conv-4", start.Add(40*time.Minute), "replace "+idOf(t, db, vault, jwtReversal)+": "+cookieDecision)
		}
		saying(t, db, vault, "conv-5", start.Add(50*time.Minute), "replace "+idOf(t, db, vault, other)+": "+cookieDecision)
		promote(1, "put back")
	}
}

// The user's yes to the reworded replacement is a yes to what it replaced,
// wherever in the rewording they gave it.
func TestARewordedReplacementTheUserAcceptedLastStillReplaces(t *testing.T) {
	db, vault := reviewVault(t, false)
	start := time.Now().Add(-2 * time.Hour)
	for m, conv := range []string{"conv-1", "conv-1b", "conv-1c"} {
		sittingAt(t, db, vault, start, conv, m, cookieDecision)
	}
	if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
		t.Fatal(err)
	}
	if err := memory.Accept(db, onlyPending(t, db).ID); err != nil {
		t.Fatal(err)
	}
	saying(t, db, vault, "conv-2", start.Add(30*time.Minute), "replace "+idOf(t, db, vault, cookieDecision)+": "+jwtReversal)
	if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
		t.Fatal(err)
	}
	next := onlyPending(t, db)
	if err := memory.AcceptAuto(db, next.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	const reworded = "Sign in with JWT held for an hour"
	if _, err := memory.Store(db, nil, "", &memory.Memory{Text: reworded, Kind: next.Kind, Project: "kestrel", Source: "manual", Quarantined: true}); err != nil {
		t.Fatal(err)
	}
	if err := memory.Accept(db, onlyPending(t, db).ID); err != nil {
		t.Fatal(err)
	}
	if _, err := memory.Correct(db, nil, "", next.ID, &memory.Memory{Text: reworded, Source: "manual"}); err != nil {
		t.Fatal(err)
	}
	if p, err := PromoteDecisions(db, vault, "kestrel"); err != nil || p.Superseded != 1 {
		t.Errorf("%+v (%v), want the replaced decision superseded", p, err)
	}
}

// Sessions that take up the user's wordings as their own, the second in place
// of the first, have dropped nothing the user said.
func TestAReplacementRewordedTwiceStillReplacesOnceSessionsRecordBothWordings(t *testing.T) {
	const once, twice = "Sign in with JWT held for an hour", "Sign in with JWT held for ten minutes"
	db, vault := reviewVault(t, false)
	start := time.Now().Add(-2 * time.Hour)
	promote := func(want int) Promotion {
		t.Helper()
		p, err := PromoteDecisions(db, vault, "kestrel")
		if err != nil || p.Proposed != want {
			t.Fatalf("%+v (%v), want %d proposed", p, err, want)
		}
		return p
	}
	for m, conv := range []string{"conv-1", "conv-1b", "conv-1c"} {
		sittingAt(t, db, vault, start, conv, m, cookieDecision)
	}
	promote(1)
	if err := memory.Accept(db, onlyPending(t, db).ID); err != nil {
		t.Fatal(err)
	}
	saying(t, db, vault, "conv-2", start.Add(30*time.Minute), "replace "+idOf(t, db, vault, cookieDecision)+": "+jwtReversal)
	promote(1)
	id := onlyPending(t, db).ID
	if err := memory.Accept(db, id); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{once, twice} {
		c, err := memory.Correct(db, nil, "", id, &memory.Memory{Text: text, Source: "manual"})
		if err != nil {
			t.Fatal(err)
		}
		id = c.ID
	}
	sittingAt(t, db, vault, start, "conv-3", 40, once)
	saying(t, db, vault, "conv-4", start.Add(50*time.Minute), "replace "+idOf(t, db, vault, once)+": "+twice)
	if p := promote(0); p.Superseded != 1 {
		t.Errorf("superseded %d, want the replaced decision", p.Superseded)
	}
	all, err := memory.All(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].Text != twice {
		t.Errorf("standing are %+v, want only the user's last wording", all)
	}
}
