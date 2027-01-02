package session

import (
	"reflect"
	"testing"
	"time"
)

func TestAQuoteComesOffItsLineAndNamesThatEntry(t *testing.T) {
	db, vault := vaultDB(t)
	old := entryID(RefOf(KindDecision, "Use Redis"))
	c := &Checkpoint{Project: "kestrel", TS: time.Now().Unix(),
		Decisions: []string{`Keep SQLite, because it ships | user: "no servers, ever"`, "route: a | user: name"},
		Failed:    []string{`Redis | user: “too heavy for us”`},
		Questions: []string{`Which port? | user: "ask me about the port"`},
		Blockers:  []string{"CI is red\non main | USER: \"fix that build first\""},
		Updates: []string{
			"confirm " + old + ` | user: "yes, keep doing that"`,
			"replace " + old + `: Use bolt | user: "swap redis for bolt"`,
			`nonsense | user: "whatever this is"`,
		},
	}
	got := c.LiftQuotes()
	want := []Quote{
		{entryID(RefOf(KindDecision, "Keep SQLite, because it ships")), "no servers, ever"},
		{entryID(RefOf(KindDeadEnd, "Redis")), "too heavy for us"},
		{entryID(RefOf(KindQuestion, "Which port?")), "ask me about the port"},
		{entryID(RefOf(KindProblem, "CI is red on main")), "fix that build first"},
		{old, "yes, keep doing that"},
		{entryID(RefOf(KindDecision, "Use bolt")), "swap redis for bolt"},
		{"", "whatever this is"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if c.Decisions[1] != "route: a | user: name" {
		t.Errorf("a line with no quotation was cut: %q", c.Decisions[1])
	}

	c.Updates = nil
	for _, q := range got[:4] {
		c.Words = append(c.Words, q.Line())
	}
	c.Doubted = []string{"d-000000 (not found): something else"}
	words, doubted := append([]string(nil), c.Words...), c.Doubted
	if err := Commit(db, vault, c); err != nil {
		t.Fatal(err)
	}
	// From the file alone, and by the IDs the file's own entries have.
	cps, err := History(vault, "kestrel", 5)
	if err != nil || len(cps) != 1 {
		t.Fatalf("%v, %d checkpoints", err, len(cps))
	}
	if !reflect.DeepEqual(cps[0].Words, words) || !reflect.DeepEqual(cps[0].Doubted, doubted) {
		t.Fatalf("read back words %q, doubted %q", cps[0].Words, cps[0].Doubted)
	}
	st := StandingsOf(cps, nil)
	for _, q := range got[:4] {
		if s := st.ByID(q.ID); s == nil || s.Said != q.Text {
			t.Errorf("%s: %+v, want it said %q", q.ID, s, q.Text)
		}
	}
}

func TestAQuoteWithUntidyMarksIsStillTakenOffToBeChecked(t *testing.T) {
	for line, want := range map[string][2]string{
		`Keep SQLite | user: "no servers, ever".`:                 {"Keep SQLite", "no servers, ever"},
		`Keep SQLite | user: 'no servers, ever'`:                  {"Keep SQLite", "no servers, ever"},
		`Keep SQLite | user: "no servers, ever`:                   {"Keep SQLite", "no servers, ever"},
		`Keep SQLite | user: "no servers."`:                       {"Keep SQLite", "no servers."},
		`route: Redis | user: "too heavy, really" | scope: local`: {"route: Redis | scope: local", "too heavy, really"},
	} {
		c := &Checkpoint{Failed: []string{line}}
		got := c.LiftQuotes()
		if len(got) != 1 || got[0].Text != want[1] || c.Failed[0] != want[0] {
			t.Errorf("%s: got %q, left %q", line, got, c.Failed[0])
		}
	}
}

func TestOnlyWordsForAnEntryAreShownAsItsBacking(t *testing.T) {
	id := entryID(RefOf(KindDecision, "Keep SQLite"))
	first := Checkpoint{Slug: "1", TS: 100, Decisions: []string{"Keep SQLite"}, Words: []string{id + ": no servers, ever"}}
	for name, tc := range map[string]struct {
		update string
		first  Checkpoint
		want   string
	}{
		"a confirm keeps the rule itself":      {"confirm " + id, first, "no servers, ever"},
		"a suggestion to close is not backing": {"suggest close " + id + ": moving", first, "no servers, ever"},
		"a confirm fills a gap":                {"confirm " + id, Checkpoint{Slug: "1", TS: 100, Decisions: []string{"Keep SQLite"}}, "yes, keep doing that"},
	} {
		if _, err := ParseUpdate(tc.update); err != nil {
			t.Fatal(err)
		}
		st := StandingsOf([]Checkpoint{{Slug: "2", TS: 200, Updates: []string{tc.update}, Words: []string{id + ": yes, keep doing that"}}, tc.first}, nil)
		if s := st.ByID(id); s == nil || s.Said != tc.want {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

func TestEveryQuoteInAnEntryComesOffIt(t *testing.T) {
	c := &Checkpoint{Decisions: []string{`Keep SQLite | user: "no servers, ever" | scope: local | user: "it has to ship as one file"`}}
	got := c.LiftQuotes()
	id := entryID(RefOf(KindDecision, "Keep SQLite | scope: local"))
	want := []Quote{{id, "no servers, ever"}, {id, "it has to ship as one file"}}
	if !reflect.DeepEqual(got, want) || c.Decisions[0] != "Keep SQLite | scope: local" {
		t.Errorf("got %q, left %q", got, c.Decisions[0])
	}
}

func TestOnlyWhatIsInsideTheMarksIsTheUsersWords(t *testing.T) {
	for line, want := range map[string][2]string{
		`Keep SQLite | user: "no servers, ever", because it ships`:        {"Keep SQLite, because it ships", "no servers, ever"},
		`Keep SQLite | user: “no servers, ever” (said twice)`:             {"Keep SQLite (said twice)", "no servers, ever"},
		`Keep SQLite | user: "no servers"and it ships | scope: local`:     {"Keep SQLite and it ships | scope: local", "no servers"},
		`Keep SQLite | user: "no servers, ever", not "a small server"`:    {`Keep SQLite, not "a small server"`, "no servers, ever"},
		`Keep SQLite | user: "the "small" server is out" as of today`:     {"Keep SQLite as of today", `the "small" server is out`},
		`Keep SQLite | user: 'don't add the users' server', they said`:    {"Keep SQLite, they said", "don't add the users' server"},
		`Keep SQLite | user: "a 5" disk is not a server", as they put it`: {"Keep SQLite, as they put it", `a 5" disk is not a server`},
	} {
		c := &Checkpoint{Failed: []string{line}}
		got := c.LiftQuotes()
		if len(got) != 1 || got[0].Text != want[1] || c.Failed[0] != want[0] {
			t.Errorf("%s: got %q, left %q", line, got, c.Failed[0])
		}
	}
}
