package session

import (
	"reflect"
	"slices"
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
		`Keep SQLite | user: "no servers, ever" because it ships`:         {"Keep SQLite because it ships", "no servers, ever"},
		`Keep SQLite | user: "use port 5", not "a small server"`:          {`Keep SQLite, not "a small server"`, "use port 5"},
		// A mark that only the entry's own words end in is not the quote's.
		`Keep SQLite | user: 'no servers, ever', it's the users' choice`: {"Keep SQLite, it's the users' choice", "no servers, ever"},
		`Keep SQLite | user: "no servers, ever", fits a 5" disk`:         {`Keep SQLite, fits a 5" disk`, "no servers, ever"},
		// Nor is there another: a number or a plural is how the quote ended.
		`Keep the port | user: "use port 5432" because the proxy expects it`: {"Keep the port because the proxy expects it", "use port 5432"},
		`Keep SQLite | user: 'no more servers' because it ships`:             {"Keep SQLite because it ships", "no more servers"},
		// Several such marks could each be the end. The first is taken: what
		// follows it stays in the entry, where the agent's reason is not lost.
		`Keep SQLite | user: "a 5" disk on port 5432" because it ships`:          {`Keep SQLite disk on port 5432" because it ships`, "a 5"},
		`Keep SQLite | user: 'no more servers' because the users' laptops sleep`: {"Keep SQLite because the users' laptops sleep", "no more servers"},
		// No closing mark: all of it is the quote, or the end of it would stay
		// in the entry with nobody having checked it.
		`Keep SQLite | user: "keep the budget out of this`: {"Keep SQLite", "keep the budget out of this"},
	} {
		c := &Checkpoint{Failed: []string{line}}
		got := c.LiftQuotes()
		if len(got) != 1 || got[0].Text != want[1] || c.Failed[0] != want[0] {
			t.Errorf("%s: got %q, left %q", line, got, c.Failed[0])
		}
	}
}

func TestAnUpdateWithWordsAfterItsQuoteStillAnswersForItsEntry(t *testing.T) {
	for line, want := range map[string]string{
		`confirm d-4f2a91 | user: "yes, keep doing that", said today`:         "confirm d-4f2a91: said today",
		`close q-4f2a91 | user: "drop it" (said twice)`:                       "close q-4f2a91: (said twice)",
		`close q-4f2a91: answered | user: "port 80", said today`:              "close q-4f2a91: answered, said today",
		`replace d-4f2a91: Use bolt | user: "swap redis for bolt", as agreed`: "replace d-4f2a91: Use bolt, as agreed",
		// No new wording: what follows the quote is not it.
		`replace d-4f2a91 | user: "swap redis for bolt", as agreed`: "replace d-4f2a91, as agreed",
	} {
		c := &Checkpoint{Updates: []string{line}}
		if got := c.LiftQuotes(); len(got) != 1 || c.Updates[0] != want {
			t.Errorf("%s: got %q, left %q, want %q", line, got, c.Updates[0], want)
		}
	}
}

func TestASecondUpdateAfterAQuoteIsAnUpdateOfItsOwn(t *testing.T) {
	for line, want := range map[string][]string{
		`confirm d-4f2a91 | user: "yes, keep doing that"; close q-4f2a91: answered`:          {"confirm d-4f2a91", "close q-4f2a91: answered"},
		`replace d-4f2a91: Use bolt | user: "swap redis for bolt"; close q-4f2a91: answered`: {"replace d-4f2a91: Use bolt", "close q-4f2a91: answered"},
		"confirm d-4f2a91 | user: \"yes\"\r\nclose q-4f2a91: answered":                       {"confirm d-4f2a91", "close q-4f2a91: answered"},
		`confirm d-4f2a91 | user: "yes"; close q-4f2a91: answered; close p-4f2a91: fixed`:    {"confirm d-4f2a91", "close q-4f2a91: answered", "close p-4f2a91: fixed"},
		`confirm d-4f2a91 | user: "yes", as agreed; close q-4f2a91: answered`:                {"confirm d-4f2a91: as agreed", "close q-4f2a91: answered"},
		"confirm d-4f2a91 | user: \"yes\"\n2. close `q-4f2a91`: answered":                    {"confirm d-4f2a91", "2. close `q-4f2a91`: answered"},
		`confirm d-4f2a91 | user: "yes"; close q-4f2a91: answered | user: "port 80"`:         {"confirm d-4f2a91", "close q-4f2a91: answered"},
	} {
		c := &Checkpoint{Updates: []string{line, "confirm x-4f2a91"}}
		got := c.LiftQuotes()
		if !slices.Equal(c.Updates, append(want, "confirm x-4f2a91")) {
			t.Errorf("%s: left %q, want %q first", line, c.Updates, want)
		}
		if len(got) == 0 || got[0].ID == "" {
			t.Errorf("%s: got %q, want the quote kept with its entry", line, got)
		}
	}
}
