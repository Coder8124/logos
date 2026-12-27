package entries

import (
	"testing"

	"github.com/Coder8124/logos/internal/session"
)

func offered(t *testing.T, c session.Checkpoint, commits []string, earlier ...session.Checkpoint) []string {
	t.Helper()
	ix := vaultWith(t, earlier...)
	st, err := session.ReadStandings(ix.Vault, "kestrel", nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range Offer(st, c, commits) {
		out = append(out, s.Text)
	}
	return out
}

const (
	cacheRule = "Keep the invoice cache in Redis with a short expiry, because two servers share it"
	rowsAsked = "Why does the invoice importer drop the last spreadsheet row?"
)

func TestASaveOffersEarlierEntriesOnTheSameSubjectAndNotItsOwnDecision(t *testing.T) {
	c := session.Checkpoint{Agent: "codex", HostSession: "conv-2",
		Decisions: []string{"Keep the invoice cache in process with a short expiry, because Redis servers went away"}}
	got := offered(t, c, nil, session.Checkpoint{HostSession: "conv-1", Decisions: []string{cacheRule, "Name branches after the ticket, because reviewers search by it"}})
	if len(got) != 1 || got[0] != cacheRule {
		t.Errorf("offered %q", got)
	}
	if got := offered(t, c, nil, session.Checkpoint{HostSession: "conv-2", Decisions: []string{cacheRule}}); len(got) != 0 {
		t.Errorf("the session was asked about its own decision: %q", got)
	}
}

func TestACommitThatAnswersTheSessionsOwnQuestionOffersIt(t *testing.T) {
	c := session.Checkpoint{Agent: "codex", HostSession: "conv-1"}
	asked := session.Checkpoint{HostSession: "conv-1", Questions: []string{rowsAsked}}
	if got := offered(t, c, []string{"The invoice importer keeps the last spreadsheet row"}, asked); len(got) != 1 || got[0] != rowsAsked {
		t.Errorf("offered %q", got)
	}
	if got := offered(t, c, []string{"The release notes name the last version"}, asked); len(got) != 0 {
		t.Errorf("an unrelated commit offered %q", got)
	}
}

func TestARetiredEntryIsNotOfferedAgain(t *testing.T) {
	asked := session.Checkpoint{Slug: "sessions/kestrel/a", TS: 1, HostSession: "conv-1", Questions: []string{rowsAsked}}
	c := session.Checkpoint{Agent: "codex", HostSession: "conv-3", Verified: []string{"The invoice importer keeps the last spreadsheet row"}}
	st := session.StandingsOf([]session.Checkpoint{asked}, nil)
	if got := Offer(st, c, nil); len(got) != 1 {
		t.Fatalf("the open question was not offered: %v", got)
	}
	id := st.Of(session.RefOf(session.KindQuestion, rowsAsked)).ID
	closed := session.Checkpoint{Slug: "sessions/kestrel/b", TS: 2, HostSession: "conv-2", Updates: []string{"close " + id + ": header counted twice"}}
	if got := Offer(session.StandingsOf([]session.Checkpoint{asked, closed}, nil), c, nil); len(got) != 0 {
		t.Errorf("offered %q", got[0].Text)
	}
}
