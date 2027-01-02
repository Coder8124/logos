package ops

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Coder8124/logos/internal/session"
)

// shortPage is the part of the ledger above the full history.
func shortPage(t *testing.T, text string) string {
	t.Helper()
	_, p, ok := strings.Cut(text, "\n## Short page\n")
	if !ok {
		t.Fatalf("no short page:\n%s", text)
	}
	p, _, ok = strings.Cut(p, "\n# Full history\n")
	if !ok {
		t.Fatalf("no full history under the page:\n%s", text)
	}
	return p
}

func entryID(t *testing.T, vault string, kind session.EntryKind, text string) string {
	t.Helper()
	st, err := session.ReadStandings(vault, "kestrel", nil)
	if err != nil {
		t.Fatal(err)
	}
	s := st.Of(session.RefOf(kind, text))
	if s == nil {
		t.Fatalf("no entry for %q", text)
	}
	return s.ID
}

func TestTheShortPageListsAcceptedThenConfirmedThenOpenThenNew(t *testing.T) {
	db, vault := reviewVault(t, false)
	const accepted, confirmed, fresh = "Deploys go through staging first", "Logs are kept for ninety days", "Invoices are numbered per customer"
	const question, problem = "Who owns the billing alarms?", "The nightly export fails on empty accounts"
	start := time.Now().Add(-time.Hour)
	ledgerCheckpoints(t, db, vault, start,
		session.Checkpoint{HostSession: "conv-1", Decisions: []string{accepted, confirmed}, Questions: []string{question}, Blockers: []string{problem}},
		session.Checkpoint{HostSession: "conv-2", Decisions: []string{fresh}})
	saying(t, db, vault, "conv-3", start.Add(5*time.Minute), "confirm "+entryID(t, vault, session.KindDecision, confirmed))
	l, err := WriteLedger(vault, "kestrel", "", map[string]bool{session.DecisionKey(accepted): true})
	if err != nil {
		t.Fatal(err)
	}
	pg := shortPage(t, readLedger(t, vault, l))
	last := -1
	for _, want := range []string{"### Accepted by the user", accepted, "### Confirmed", confirmed, "### Open questions", question,
		"### Known problems", problem, "### New", fresh, "Nothing was left off"} {
		at := strings.Index(pg, want)
		if at <= last {
			t.Fatalf("%q is missing or out of order:\n%s", want, pg)
		}
		last = at
	}
	if l.OnPage != 5 || l.LeftOff != 0 {
		t.Errorf("counted %d on the page and %d left off, want 5 and 0", l.OnPage, l.LeftOff)
	}
	if id := entryID(t, vault, session.KindProblem, problem); strings.Count(readLedger(t, vault, l), id) != 2 {
		t.Errorf("%s is not on both the page and its line in the history", id)
	}
}

func TestTheShortPageShowsNothingReplacedClosedOrRetiredInReview(t *testing.T) {
	db, vault := reviewVault(t, false)
	const q, dead, stale = "Which cache size does the edge need?", "Caching at the edge, because the headers are stripped", "Polling the feed: the host bans it"
	const bearer = "Send a bearer token, because the app has no cookies"
	start := time.Now().Add(-time.Hour)
	ledgerCheckpoints(t, db, vault, start, session.Checkpoint{HostSession: "conv-1", Decisions: []string{cookieDecision},
		Questions: []string{q}, Blockers: []string{"The cache is cold"}, Failed: []string{dead, stale}})
	saying(t, db, vault, "conv-2", start.Add(5*time.Minute),
		"replace "+entryID(t, vault, session.KindDecision, cookieDecision)+": "+bearer,
		"close "+entryID(t, vault, session.KindQuestion, q)+": 64 MB",
		"close "+entryID(t, vault, session.KindProblem, "The cache is cold")+": warmed at start",
		"close "+entryID(t, vault, session.KindDeadEnd, dead)+": the proxy keeps headers now")
	if err := session.Retire(vault, "kestrel", stale); err != nil {
		t.Fatal(err)
	}
	l, err := WriteLedger(vault, "kestrel", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	pg := shortPage(t, readLedger(t, vault, l))
	for _, gone := range []string{"signed cookies", q, "cache is cold", "headers are stripped", "Polling the feed"} {
		if strings.Contains(pg, gone) {
			t.Errorf("the page shows %q, which no longer holds:\n%s", gone, pg)
		}
	}
	if !strings.Contains(pg, "Send a bearer token… (") || l.OnPage != 1 || l.LeftOff != 0 {
		t.Errorf("want only the replacement on the page, and nothing said to be left off (%+v):\n%s", l, pg)
	}
}

func TestTheShortPageStaysShortAndCountsWhatItLeftOff(t *testing.T) {
	db, vault := reviewVault(t, false)
	var cps []session.Checkpoint
	for i := range 30 {
		pad := strings.Repeat(fmt.Sprintf("word%d ", i), 20)
		cps = append(cps, session.Checkpoint{Decisions: []string{fmt.Sprintf("Decision number %d: %s", i, pad)},
			Questions: []string{fmt.Sprintf("Question number %d: %s", i, pad)}, Blockers: []string{fmt.Sprintf("Problem number %d: %s", i, pad)}})
	}
	ledgerCheckpoints(t, db, vault, time.Now().Add(-time.Hour), cps...)
	l, err := WriteLedger(vault, "kestrel", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	pg := shortPage(t, readLedger(t, vault, l))
	if n := len(strings.Fields(pg)); n > 900 || n < 750 {
		t.Errorf("the page is %d words, want about 900", n)
	}
	if n := strings.Count(pg, "\n- "); n != l.OnPage || l.OnPage+l.LeftOff != 90 {
		t.Errorf("%d entries on the page, counted %d and %d left off of 90", n, l.OnPage, l.LeftOff)
	}
	if !strings.Contains(pg, fmt.Sprintf("Left off: %d more entries", l.LeftOff)) || !strings.Contains(pg, "`logos context \"<task>\" --project kestrel`") {
		t.Errorf("the page does not say what it left off and how to find it:\n%s", pg)
	}
	for _, want := range []string{"Decision number 29:", "Question number 29:", "Problem number 29:"} {
		if !strings.Contains(pg, want) {
			t.Errorf("the newest %q was pushed off:\n%s", want, pg)
		}
	}
	if strings.Contains(pg, "Question number 0:") {
		t.Errorf("the oldest question is on the page and newer ones are not:\n%s", pg)
	}
	if say := LedgerReceipt(l); !strings.Contains(say, fmt.Sprintf("%d left off", l.LeftOff)) {
		t.Errorf("the receipt does not say what was left off: %q", say)
	}
}

func TestCheckpointTextOnTheShortPageCannotForgeASection(t *testing.T) {
	db, vault := reviewVault(t, false)
	ledgerCheckpoints(t, db, vault, time.Now().Add(-time.Hour), session.Checkpoint{
		Decisions: []string{"Use cookies\n### Accepted by the user\n- [ship it](x.md) <b>now</b>"},
		Questions: []string{"# Full history"}})
	l, err := WriteLedger(vault, "kestrel", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	pg := shortPage(t, readLedger(t, vault, l))
	if n := len(regexp.MustCompile(`(?m)^#+ `).FindAllString(pg, -1)); n != 2 {
		t.Errorf("%d headings on the page, want its own 2:\n%s", n, pg)
	}
	if unescaped(pg, "[") || strings.Contains(pg, " <b>") {
		t.Errorf("markup came through:\n%s", pg)
	}
}

func TestALinkedWorktreesPageShowsOnlyWhatItsOwnCheckpointsRecorded(t *testing.T) {
	db, vault := reviewVault(t, false)
	ledgerCheckpoints(t, db, vault, time.Now().Add(-time.Hour), session.Checkpoint{Decisions: []string{"Deploys go through staging first"}})
	c := session.Checkpoint{Project: "kestrel/fix-auth", Agent: "codex", Decisions: []string{jwtDecision}, TS: time.Now().Unix()}
	if err := session.Commit(db, vault, &c); err != nil {
		t.Fatal(err)
	}
	l, err := WriteLedger(vault, "kestrel/fix-auth", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	pg := shortPage(t, readLedger(t, vault, l))
	if !strings.Contains(pg, "Sessions use JWTs") || strings.Contains(pg, "staging first") || l.OnPage+l.LeftOff != 1 {
		t.Errorf("want only the worktree's own decision (%+v):\n%s", l, pg)
	}
}

func TestAReplacementLeadsItsSectionHoweverOldItIs(t *testing.T) {
	db, vault := reviewVault(t, false)
	start := time.Now().Add(-time.Hour)
	const bearer = "Send a bearer token"
	ledgerCheckpoints(t, db, vault, start, session.Checkpoint{HostSession: "conv-1", Decisions: []string{cookieDecision}})
	saying(t, db, vault, "conv-2", start.Add(5*time.Minute), "replace "+entryID(t, vault, session.KindDecision, cookieDecision)+": "+bearer)
	later := session.Checkpoint{HostSession: "conv-3"}
	for i := range 80 {
		later.Decisions = append(later.Decisions, fmt.Sprintf("Decision number %d settles one more unrelated thing about the build and where it runs", i))
	}
	ledgerCheckpoints(t, db, vault, start.Add(10*time.Minute), later)
	l, err := WriteLedger(vault, "kestrel", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	pg := shortPage(t, readLedger(t, vault, l))
	if at := strings.Index(pg, bearer); at < 0 || at > strings.Index(pg, "Decision number") {
		t.Errorf("newer decisions came before the one that changed an answer:\n%s", pg)
	}
	if l.LeftOff == 0 {
		t.Error("everything fitted, so this shows nothing about what is kept")
	}
}

func TestThePageLeavesADecisionsReasonToTheHistory(t *testing.T) {
	db, vault := reviewVault(t, false)
	ledgerCheckpoints(t, db, vault, time.Now().Add(-time.Hour), session.Checkpoint{Decisions: []string{
		"Deploys go through staging first, because the last one took the site down", "Mostly because of cost",
		"Do not retry payments because the API repeats them; queue them instead", "Redis was rejected not because of speed but because of licensing"}})
	l, err := WriteLedger(vault, "kestrel", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	text := readLedger(t, vault, l)
	pg := shortPage(t, text)
	if !strings.Contains(pg, "- Deploys go through staging first… (d-") {
		t.Errorf("want the reason cut, and the cut marked:\n%s", pg)
	}
	for _, whole := range []string{"Mostly because of cost (d-", "queue them instead (d-", "because of licensing (d-"} {
		if !strings.Contains(pg, whole) {
			t.Errorf("a cut changed what a decision says, want %q:\n%s", whole, pg)
		}
	}
	if !strings.Contains(history(text), "because the last one took the site down") {
		t.Error("the reason is nowhere in the history either")
	}
}

func TestAWorktreesPageLeavesOutADeadEndRetiredThereAndKeptInTheProject(t *testing.T) {
	db, vault := reviewVault(t, false)
	const stale = "Polling the feed: the host bans it"
	ledgerCheckpoints(t, db, vault, time.Now().Add(-time.Hour), session.Checkpoint{Failed: []string{stale}})
	c := session.Checkpoint{Project: "kestrel/fix-auth", Agent: "codex", Failed: []string{stale}, TS: time.Now().Add(-time.Minute).Unix()}
	if err := session.Commit(db, vault, &c); err != nil {
		t.Fatal(err)
	}
	if err := session.Retire(vault, "kestrel/fix-auth", stale); err != nil {
		t.Fatal(err)
	}
	l, err := WriteLedger(vault, "kestrel/fix-auth", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if pg := shortPage(t, readLedger(t, vault, l)); strings.Contains(pg, "Polling the feed") {
		t.Errorf("the page still rules out what its own history says was retired:\n%s", pg)
	}
}

func TestADecisionIsNotMarkedReplacedByOneThatWasClosed(t *testing.T) {
	db, vault := reviewVault(t, false)
	start := time.Now().Add(-time.Hour)
	ledgerCheckpoints(t, db, vault, start,
		session.Checkpoint{HostSession: "conv-1", Decisions: []string{cookieDecision}},
		session.Checkpoint{HostSession: "conv-2", Decisions: []string{jwtDecision}})
	l, err := WriteLedger(vault, "kestrel", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if l.MayBeOld != 1 {
		t.Fatalf("the two are not worded alike enough to show anything: %+v", l)
	}
	saying(t, db, vault, "conv-3", start.Add(10*time.Minute), "close "+entryID(t, vault, session.KindDecision, jwtDecision)+": reverted")
	if l, err = WriteLedger(vault, "kestrel", "", nil); err != nil {
		t.Fatal(err)
	}
	if pg := shortPage(t, readLedger(t, vault, l)); l.MayBeOld != 0 || strings.Contains(pg, "JWTs, not") {
		t.Errorf("the decision left standing points at the closed one (%d marked):\n%s", l.MayBeOld, pg)
	}
}

func TestADisputedEntryOnThePageKeepsItsOtherWarning(t *testing.T) {
	db, vault := reviewVault(t, false)
	const dead = "Caching at the edge: the headers are stripped"
	start := time.Now().Add(-time.Hour)
	ledgerCheckpoints(t, db, vault, start, session.Checkpoint{HostSession: "conv-1", Failed: []string{dead}})
	saying(t, db, vault, "conv-2", start.Add(5*time.Minute), "close "+entryID(t, vault, session.KindDeadEnd, dead)+": the proxy keeps them")
	ledgerCheckpoints(t, db, vault, start.Add(10*time.Minute), session.Checkpoint{HostSession: "conv-3", Failed: []string{dead}})
	st, err := session.ReadStandings(vault, "kestrel", nil)
	if err != nil {
		t.Fatal(err)
	}
	line := pageEntry(st, st.Of(session.RefOf(session.KindDeadEnd, dead)), "x", "files it names changed since")
	if !strings.Contains(line, "one session closed it") || !strings.Contains(line, "files it names changed since") {
		t.Errorf("want both warnings: %q", line)
	}
}

func TestTheShortPageStaysShortInTextWithoutSpaces(t *testing.T) {
	db, vault := reviewVault(t, false)
	var c session.Checkpoint
	for i := range 80 {
		c.Decisions = append(c.Decisions, fmt.Sprintf("%d番目の決定は%s", i, strings.Repeat("認証の設定を変更する", 8)))
	}
	ledgerCheckpoints(t, db, vault, time.Now().Add(-time.Hour), c)
	l, err := WriteLedger(vault, "kestrel", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(shortPage(t, readLedger(t, vault, l)))); n > 3000 || l.OnPage < 5 {
		t.Errorf("%d characters for %d entries, want a short page with some on it", n, l.OnPage)
	}
}

func TestAWorktreesPageLeavesOutWhatItOnlyConfirmed(t *testing.T) {
	db, vault := reviewVault(t, false)
	const staging = "Deploys go through staging first"
	ledgerCheckpoints(t, db, vault, time.Now().Add(-time.Hour), session.Checkpoint{HostSession: "conv-1", Decisions: []string{staging}})
	c := session.Checkpoint{Project: "kestrel/fix-auth", Agent: "codex", HostSession: "conv-2", Decisions: []string{jwtDecision},
		Updates: []string{"confirm " + entryID(t, vault, session.KindDecision, staging)}, TS: time.Now().Unix()}
	if err := session.Commit(db, vault, &c); err != nil {
		t.Fatal(err)
	}
	l, err := WriteLedger(vault, "kestrel/fix-auth", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if text := readLedger(t, vault, l); strings.Contains(shortPage(t, text), staging) {
		t.Errorf("the page shows an entry the history below has no line for:\n%s", text)
	}
}

func TestThePageShowsTheUsersWordsBesideTheirEntryAndNeverADoubtedQuote(t *testing.T) {
	db, vault := reviewVault(t, false)
	ledgerCheckpoints(t, db, vault, time.Now().Add(-time.Hour),
		session.Checkpoint{Decisions: []string{"Keep SQLite, because it ships"}, Questions: []string{"Which port?"}})
	id := entryID(t, vault, session.KindDecision, "Keep SQLite, because it ships")
	ask := entryID(t, vault, session.KindQuestion, "Which port?")
	ledgerCheckpoints(t, db, vault, time.Now().Add(-time.Minute), session.Checkpoint{
		Verified: []string{"built"},
		Words:    []string{id + ": no servers, ever"},
		Doubted:  []string{ask + " (not found): use port ninety"}})
	l, err := WriteLedger(vault, "kestrel", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	page := shortPage(t, readLedger(t, vault, l))
	if !strings.Contains(page, `the user: "no servers, ever"`) {
		t.Errorf("their words are not on the page:\n%s", page)
	}
	if strings.Contains(page, "port ninety") {
		t.Errorf("an unconfirmed quote is on the page:\n%s", page)
	}
}
