package entries

import (
	"testing"
	"time"

	"github.com/Coder8124/logos/internal/session"
)

func TestOldEntriesAreTheOnesOnlyTheUserCanSettleDisagreementsFirst(t *testing.T) {
	now := time.Now()
	at := func(days int, conv string, c session.Checkpoint) session.Checkpoint {
		c.TS, c.HostSession, c.Slug, c.Agent = now.AddDate(0, 0, -days).Unix(), conv, "s/"+conv, "codex"
		return c
	}
	cps := []session.Checkpoint{
		at(60, "a", session.Checkpoint{Decisions: []string{"older one waits", "both sides argue", "held twice"}}),
		at(50, "b", session.Checkpoint{Decisions: []string{"newer one waits", "held twice"}}),
		at(2, "c", session.Checkpoint{Decisions: []string{"too new to ask about", "an agent has a view"}}),
	}
	id := func(text string) string {
		return session.StandingsOf(cps, nil).Of(session.RefOf(session.KindDecision, text)).ID
	}
	cps = append(cps,
		at(1, "d", session.Checkpoint{Updates: []string{
			"close " + id("both sides argue") + ": gone", "suggest close " + id("an agent has a view") + ": gone"}}),
		at(0, "e", session.Checkpoint{Updates: []string{"confirm " + id("both sides argue")}}))

	list := func(answers ...session.Answer) (out []string) {
		for _, s := range Old(session.StandingsOf(cps, nil, answers...), now) {
			out = append(out, s.Text)
		}
		return out
	}
	want := func(got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("got %q, want %q", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("got %q, want %q", got, want)
			}
		}
	}
	want(list(), "both sides argue", "an agent has a view", "newer one waits", "older one waits")
	skip := session.Answer{Verdict: session.AnswerSkipped, ID: id("both sides argue"), TS: now.Unix()}
	want(list(skip), "an agent has a view", "newer one waits", "older one waits", "both sides argue")
}
