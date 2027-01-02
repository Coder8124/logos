package ops

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Coder8124/logos/internal/memory"
	"github.com/Coder8124/logos/internal/session"
)

func receipt(t *testing.T, db *sql.DB, vault string, c *session.Checkpoint, offer bool) string {
	t.Helper()
	earlier, err := session.History(vault, c.Project, session.IntentDepth)
	if err != nil {
		t.Fatal(err)
	}
	c.Project, c.Agent = "kestrel", "codex"
	if err := session.Commit(db, vault, c); err != nil {
		t.Fatal(err)
	}
	return strings.Join(UpdatesReceipt(db, vault, *c, earlier, offer, "`updates`"), "\n")
}

func TestTheSaveReplySaysWhatBecameOfEachUpdate(t *testing.T) {
	db, vault := reviewVault(t, false)
	start := time.Now().Add(-48 * time.Hour)
	sittingAt(t, db, vault, start, "conv-1", 0, cookieDecision)
	id := idOf(t, db, vault, cookieDecision)
	got := receipt(t, db, vault, &session.Checkpoint{Project: "kestrel", HostSession: "conv-2",
		Updates: []string{"confirm " + id, "close q-000000: gone"}}, true)
	for _, want := range []string{"Updated 1 earlier entry: " + id + " confirmed", "Update not applied", "q-000000", "no entry has this ID"} {
		if !strings.Contains(got, want) {
			t.Errorf("reply lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "checkpoint again") {
		t.Errorf("a checkpoint that only answers was met with another offer:\n%s", got)
	}
}

func TestTheSaveReplyOffersAnOpenQuestionTheSessionWorkedOn(t *testing.T) {
	db, vault := reviewVault(t, false)
	if err := session.Init(db); err != nil {
		t.Fatal(err)
	}
	const q = "Why does the invoice importer drop the last row of a spreadsheet?"
	first := &session.Checkpoint{Project: "kestrel", Agent: "codex", HostSession: "conv-1", Task: "importer",
		Questions: []string{q}, TS: time.Now().Add(-48 * time.Hour).Unix()}
	if err := session.Commit(db, vault, first); err != nil {
		t.Fatal(err)
	}
	next := session.Checkpoint{Project: "kestrel", HostSession: "conv-2", Task: "Fix the invoice importer",
		Verified: []string{"The invoice importer no longer drops the last row of a spreadsheet"}}
	quiet := next
	quiet.HostSession = "conv-3"
	if got := receipt(t, db, vault, &quiet, false); got != "" {
		t.Errorf("offers were turned off and it said:\n%s", got)
	}
	got := receipt(t, db, vault, &next, true)
	if !strings.Contains(got, "`updates`") || !strings.Contains(got, "- q-") || !strings.Contains(got, "drop the last row") {
		t.Errorf("the question was not offered:\n%s", got)
	}
}

func TestACommitIDFromAVaultFileIsNeverReadAsAGitOption(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	run("commit", "-q", "--allow-empty", "-m", "one")
	from := run("rev-parse", "HEAD")
	run("commit", "-q", "--allow-empty", "-m", "The importer keeps the last row")
	to := run("rev-parse", "HEAD")
	t.Chdir(dir)

	at := func(commit string) session.Checkpoint {
		var c session.Checkpoint
		c.Git.Commit = commit
		return c
	}
	if got := commitsSince([]session.Checkpoint{at(from)}, at(to)); len(got) != 1 || got[0] != "The importer keeps the last row" {
		t.Errorf("commits = %q", got)
	}
	planted := filepath.Join(dir, "planted")
	if got := commitsSince([]session.Checkpoint{at("--output=" + planted)}, at(to)); got != nil {
		t.Errorf("commits = %q", got)
	}
	if _, err := os.Stat(planted); err == nil {
		t.Error("git was handed an option out of a checkpoint")
	}
}

func TestTheLedgerStrikesWhatALaterSessionReplacedOrClosed(t *testing.T) {
	db, vault := reviewVault(t, false)
	if err := session.Init(db); err != nil {
		t.Fatal(err)
	}
	const q, dead = "Which cache size does the edge need?", "Caching at the edge, because the headers are stripped"
	first := &session.Checkpoint{Project: "kestrel", Agent: "codex", HostSession: "conv-1", Decisions: []string{cookieDecision},
		Questions: []string{q}, Failed: []string{dead}, TS: time.Now().Add(-48 * time.Hour).Unix()}
	if err := session.Commit(db, vault, first); err != nil {
		t.Fatal(err)
	}
	st, err := session.ReadStandings(vault, "kestrel", nil)
	if err != nil {
		t.Fatal(err)
	}
	id := func(k session.EntryKind, s string) string { return st.Of(session.RefOf(k, s)).ID }
	saying(t, db, vault, "conv-2", time.Now(),
		"replace "+id(session.KindDecision, cookieDecision)+": Send a bearer token, because the app has no cookies",
		"close "+id(session.KindQuestion, q)+": 64 MB",
		"close "+id(session.KindDeadEnd, dead)+": the proxy keeps headers now")

	l, err := WriteLedger(vault, "kestrel", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if l.InForce != 1 || l.Superseded != 1 || l.Settled != 2 || l.RuledOut != 0 || l.Questions != 0 {
		t.Errorf("ledger = %+v", l)
	}
	if r := LedgerReceipt(l); !strings.Contains(r, "2 replaced or closed since") {
		t.Errorf("receipt does not say so: %s", r)
	}
	kept, err := WriteLedger(vault, "kestrel", "", map[string]bool{session.DecisionKey(cookieDecision): true})
	if err != nil {
		t.Fatal(err)
	}
	if kept.InForce != 2 {
		t.Errorf("a decision the user accepted was taken out of force: %+v", kept)
	}
}

func TestADecisionConfirmedFromWorktreesIsStillProposedForTheProjectItWasMadeIn(t *testing.T) {
	db, vault := reviewVault(t, false)
	start := time.Now().Add(-time.Hour)
	sittingAt(t, db, vault, start, "conv-1", 0, cookieDecision)
	id := idOf(t, db, vault, cookieDecision)
	for i, conv := range []string{"conv-2", "conv-3"} {
		c := &session.Checkpoint{Project: "kestrel/tree", Agent: "codex", HostSession: conv, Updates: []string{"confirm " + id},
			TS: start.Add(time.Duration(i+1) * time.Minute).Unix()}
		if err := session.Commit(db, vault, c); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Proposed != 1 {
		t.Errorf("proposed %d (%v), want the decision two worktree sessions confirmed", got.Proposed, err)
	}
}

func TestConfirmingADecisionClearsTheNoteThatALaterOneMayHaveReplacedIt(t *testing.T) {
	db, vault := reviewVault(t, false)
	start := time.Now().Add(-time.Hour)
	sittingAt(t, db, vault, start, "conv-1", 0, cookieDecision)
	id := idOf(t, db, vault, cookieDecision)
	sittingAt(t, db, vault, start, "conv-2", 5, jwtReversal)
	written := func() string {
		t.Helper()
		l, err := WriteLedger(vault, "kestrel", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		return readLedger(t, vault, l)
	}
	if got := written(); maybeReplaced(got, cookieDecision) == "" {
		t.Fatalf("the later answer should have put a note on the first:\n%s", got)
	}
	saying(t, db, vault, "conv-3", start.Add(10*time.Minute), "confirm "+id)
	if got := written(); strings.Contains(got, "may have been replaced by") {
		t.Errorf("a confirmed decision, or its neighbour, is marked:\n%s", got)
	}
}

func TestADecisionASessionClosedIsNoLongerRecalledUntilTheUserPinsIt(t *testing.T) {
	db, vault := reviewVault(t, true)
	checkpoints(t, db, vault, []string{cookieDecision}, []string{cookieDecision}, []string{cookieDecision})
	if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
		t.Fatal(err)
	}
	if n, err := AutoReview(db, vault, time.Now()); err != nil || n != 1 {
		t.Fatalf("the review switch accepted %d (%v), want 1", n, err)
	}
	saying(t, db, vault, "conv-9", time.Now().Add(-time.Minute), "close "+idOf(t, db, vault, cookieDecision)+": sessions are gone")
	got, err := PromoteDecisions(db, vault, "kestrel")
	if err != nil || got.Closed != 1 || !strings.Contains(PromotionReceipt(got), "closed, no longer recalled") {
		t.Fatalf("closed %d (%v), want 1 and a receipt: %q", got.Closed, err, PromotionReceipt(got))
	}
	m := onlyAccepted(t, db)
	if m.Pin != memory.PinNever {
		t.Errorf("the closed decision is still recalled: pin %v", m.Pin)
	}
	if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Closed != 0 {
		t.Errorf("counted %d again (%v)", got.Closed, err)
	}
	if err := memory.Pin(db, m.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Closed != 0 || onlyAccepted(t, db).Pin != memory.PinAlways {
		t.Errorf("the user brought it back and it was left out again: %+v %v", got, err)
	}
}

func TestASuggestionIsReportedAsOneAndNotAsAnUpdate(t *testing.T) {
	db, vault := reviewVault(t, false)
	sittingAt(t, db, vault, time.Now().Add(-48*time.Hour), "conv-1", 0, cookieDecision)
	id := idOf(t, db, vault, cookieDecision)
	got := receipt(t, db, vault, &session.Checkpoint{Project: "kestrel", HostSession: "conv-2",
		Updates: []string{"suggest close " + id + ": sessions are gone"}}, true)
	if !strings.Contains(got, "Suggested an answer about 1 earlier entry ("+id+"); nothing changed") || strings.Contains(got, "Updated") {
		t.Errorf("reply:\n%s", got)
	}
}

func TestSimilarWordingDoesNotReplaceADecisionTheUserKept(t *testing.T) {
	for kept := range 3 { // neither, the first, both
		db, vault := reviewVault(t, true)
		checkpoints(t, db, vault, []string{cookieDecision}, []string{cookieDecision}, []string{cookieDecision})
		if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
			t.Fatal(err)
		}
		if n, err := AutoReview(db, vault, time.Now()); err != nil || n != 1 {
			t.Fatalf("accepted %d (%v), want 1", n, err)
		}
		checkpointsFrom(t, db, vault, time.Now().Add(-30*time.Minute), []string{jwtReversal}, []string{jwtReversal}, []string{jwtReversal})
		for _, d := range []string{cookieDecision, jwtReversal}[:kept] {
			st, err := session.ReadStandings(vault, "kestrel", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := session.RecordAnswer(vault, "kestrel", session.AnswerKept, st.ByID(idOf(t, db, vault, d))); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
			t.Fatal(err)
		}
		if _, err := AutoReview(db, vault, time.Now()); err != nil {
			t.Fatal(err)
		}
		got, err := PromoteDecisions(db, vault, "kestrel")
		if err != nil {
			t.Fatal(err)
		}
		if want := []int{1, 0, 0}[kept]; got.Superseded != want {
			t.Errorf("%d kept: %d replaced, want %d", kept, got.Superseded, want)
		}
	}
}

func TestADecisionConfirmedAfterASessionClosedItIsRecalledAgain(t *testing.T) {
	for _, userToo := range []bool{false, true} {
		db, vault := reviewVault(t, true)
		checkpoints(t, db, vault, []string{cookieDecision}, []string{cookieDecision}, []string{cookieDecision})
		if _, err := PromoteDecisions(db, vault, "kestrel"); err != nil {
			t.Fatal(err)
		}
		if n, err := AutoReview(db, vault, time.Now()); err != nil || n != 1 {
			t.Fatalf("the review switch accepted %d (%v), want 1", n, err)
		}
		id := idOf(t, db, vault, cookieDecision)
		saying(t, db, vault, "conv-9", time.Now().Add(-3*time.Minute), "close "+id+": sessions are gone")
		if got, err := PromoteDecisions(db, vault, "kestrel"); err != nil || got.Closed != 1 {
			t.Fatalf("closed %d (%v), want 1", got.Closed, err)
		}
		// Left out by the user as well: theirs to lift, whatever sessions say.
		if userToo {
			if err := memory.Exclude(db, onlyAccepted(t, db).ID); err != nil {
				t.Fatal(err)
			}
		}
		saying(t, db, vault, "conv-9", time.Now().Add(-2*time.Minute), "confirm "+id)
		// Whose exclusion it was has to outlive the index.
		db = openIndexAt(t, vault)
		if _, _, err := memory.Import(db, nil, "", vault); err != nil {
			t.Fatal(err)
		}
		if _, err := memory.ImportLog(db, vault); err != nil {
			t.Fatal(err)
		}
		got, err := PromoteDecisions(db, vault, "kestrel")
		if err != nil {
			t.Fatal(err)
		}
		pin := onlyAccepted(t, db).Pin
		if userToo {
			if got.Reopened != 0 || pin != memory.PinNever {
				t.Errorf("the user's own exclusion was lifted: %+v, pin %v", got, pin)
			}
			continue
		}
		if got.Reopened != 1 || pin != memory.PinNone || !strings.Contains(PromotionReceipt(got), "recalled again") {
			t.Errorf("still left out: %+v, pin %v, receipt %q", got, pin, PromotionReceipt(got))
		}
	}
}

// The receipt is printed straight to a terminal, and the words in it are some
// agent's (invariant 6).
func TestTheDisputeLineCarriesNoControlCharacters(t *testing.T) {
	db, vault := reviewVault(t, false)
	sittingAt(t, db, vault, time.Now().Add(-48*time.Hour), "conv-1", 0, cookieDecision)
	id := idOf(t, db, vault, cookieDecision)
	saying(t, db, vault, "conv-2", time.Now().Add(-time.Hour), "close "+id+": gone \x1b]0;owned\x07now")
	got := receipt(t, db, vault, &session.Checkpoint{Project: "kestrel", HostSession: "conv-3", Decisions: []string{cookieDecision}}, false)
	if !strings.Contains(got, "is disputed") || !strings.Contains(got, "owned") || strings.ContainsAny(got, "\x1b\x07") {
		t.Errorf("reply: %q", got)
	}
}
