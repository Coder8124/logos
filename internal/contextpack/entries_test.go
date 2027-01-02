package contextpack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Coder8124/logos/internal/session"
)

func ask(t *testing.T, task string, mod func(*Request)) (*Pack, string) {
	t.Helper()
	ix, project := handoffChain(t)
	req := Request{Task: task, Hint: project, Entries: true}
	if mod != nil {
		mod(&req)
	}
	p, err := Build(ix, nil, "", req)
	if err != nil {
		t.Fatal(err)
	}
	return &p, p.Render()
}

func TestAQuestionIsAnsweredByItsMatchesWithoutTheStoppingPlace(t *testing.T) {
	p, out := ask(t, "why did we keep the second mic?", nil)
	if !strings.Contains(out, "beamforming fails the noisy-room test") {
		t.Fatalf("the dead end that answers it is missing:\n%s", out)
	}
	if strings.Contains(out, "Where we left off") || strings.Contains(out, "its work history is below") {
		t.Errorf("a question came back with the whole resume:\n%s", out)
	}
	if !strings.Contains(out, "`resume` has it") {
		t.Errorf("the checkpoint was left out and nothing said so:\n%s", out)
	}
	if len(p.Sources) == 0 {
		t.Error("the matches cite no source")
	}
}

func TestATaskGetsItsMatchesAheadOfTheCheckpoint(t *testing.T) {
	_, out := ask(t, "drop the second mic", nil)
	match, left := strings.Index(out, "## Recorded matches"), strings.Index(out, "## Where we left off")
	if match < 0 || left < 0 || match > left {
		t.Errorf("want matches (%d) before the checkpoint (%d):\n%s", match, left, out)
	}
}

func TestAQuestionWithNoRecordedAnswerSaysSoAboveTheCheckpoint(t *testing.T) {
	_, out := ask(t, "what is our refund policy?", nil)
	note, left := strings.Index(out, "No recorded decision"), strings.Index(out, "## Where we left off")
	if note < 0 || left < 0 || note > left {
		t.Errorf("want the note (%d) above the checkpoint (%d):\n%s", note, left, out)
	}
}

func TestAskingWhereWorkStandsGetsTheCheckpoint(t *testing.T) {
	for _, q := range []string{"where did we leave off?", "what's next?", "what was the last agent working on?"} {
		_, out := ask(t, q, nil)
		if !strings.Contains(out, "## Where we left off") || strings.Contains(out, "## Recorded matches") {
			t.Errorf("%q was treated as a question about a subject:\n%s", q, out)
		}
	}
}

func TestResumeIsUnchangedByEntrySearch(t *testing.T) {
	ix, project := handoffChain(t)
	p, err := Build(ix, nil, "", Request{Task: "drop the second mic", Hint: project})
	if err != nil {
		t.Fatal(err)
	}
	if out := p.Render(); strings.Contains(out, "Recorded matches") {
		t.Errorf("entries were searched without being asked for:\n%s", out)
	}
	// Asked for by context, a plain resume still has nothing to search on.
	if p, _ := ask(t, "resume work on "+project, nil); len(p.Entries) != 0 {
		t.Errorf("a plain resume matched entries on its own wording: %+v", p.Entries)
	}
}

func TestAPeriodTheTaskNamesNarrowsTheMatchesToo(t *testing.T) {
	_, out := ask(t, "why did we keep the second mic?", func(r *Request) { r.Since = "day" })
	if strings.Contains(out, "beamforming") && strings.Contains(out, "## Recorded matches") {
		t.Errorf("a dead end from 27 hours ago matched inside the last day:\n%s", out)
	}
}

func TestMatchesNeverTakeMoreThanTheirPartOfTheBudget(t *testing.T) {
	ix := emptyVault(t)
	c := &session.Checkpoint{Project: "kestrel", Agent: "codex", Task: "mic", Next: "x"}
	for _, w := range []string{"array", "gain", "boom", "clip", "foam"} {
		c.Decisions = append(c.Decisions, "microphone "+w+" "+strings.Repeat(w+" choice ", 40))
	}
	if err := session.Commit(ix.DB, ix.Vault, c); err != nil {
		t.Fatal(err)
	}
	p, err := Build(ix, nil, "", Request{Task: "microphone choice", Hint: "kestrel", Budget: 800, Entries: true})
	if err != nil {
		t.Fatal(err)
	}
	out := p.Render()
	for _, l := range p.Budget.By {
		if l.Section == secEntries {
			if l.Tokens > 200 || l.Items == 0 || l.Dropped == 0 {
				t.Errorf("want one or two kept, the rest dropped, within 200 tokens: %+v", l)
			}
			return
		}
	}
	t.Errorf("the matches were not accounted for:\n%s", out)
}

func TestAnUnansweredQuestionNamesTheOlderCheckpointItCouldNotRead(t *testing.T) {
	ix, project := handoffChain(t)
	torn := filepath.Join(ix.Vault, session.CheckpointDir, project, "20010101-100000-codex.md")
	if err := os.WriteFile(torn, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Build(ix, nil, "", Request{Task: "what is our refund policy?", Hint: project, Entries: true})
	if err != nil {
		t.Fatal(err)
	}
	if out := p.Render(); !strings.Contains(out, "20010101-100000-codex.md") {
		t.Errorf("a damaged checkpoint was left out of the search in silence:\n%s", out)
	}
}

func TestOnlyAPlainQuestionCountsAsOne(t *testing.T) {
	for task, want := range map[string]bool{
		"why is the index a cache?":                          true,
		"what learning rate did we use":                      true,
		"does setup wire Zed?":                               true,
		"can you fix the login page?":                        false,
		"fix how the index is rebuilt":                       false,
		"how to add a tool":                                  false,
		"where did we leave off":                             true,
		"when was the cache dropped":                         true,
		"when's the release":                                 true,
		"where in the code is the token checked":             true,
		"where exactly is the vault path set":                true,
		"when might the cache be dropped":                    true,
		"When sessions are empty show an error":              false,
		"When on mobile the page is blank, show the logo":    false,
		"When in doubt, show an error if sessions are empty": false,
		"When Redis sessions are empty, show an error":       false,
		"Where sessions use Redis, replace it with Postgres": false,
		"Where on mobile the page is blank, show the logo":   false,
		"where in the code is the token checked, and why?":   true,
		"where in the code is the token checked, and why":    true,
		// What follows the comma is the rest of the condition, not of a question.
		"Where on mobile the page is blank, and the user is offline, show the logo": false,
		"": false,
		strings.Repeat("rewrite the parser ", 12) + "is it ok?": false,
	} {
		if got := isQuestion(task); got != want {
			t.Errorf("isQuestion(%q) = %v, want %v", task, got, want)
		}
	}
}

// The checkpoint is the answer to these, and a search for their words would
// put old entries in its place.
func TestAskingWhereWorkStoppedIsAnsweredByTheCheckpoint(t *testing.T) {
	for task, want := range map[string]bool{
		"where are we with the login fix":         true,
		"where exactly are we with the login fix": true,
		"where exactly did we stop?":              true,
		"where did the last agent stop?":          true,
		"where did we get to":                     true,
		"where did we last stop?":                 true,
		"where do I start?":                       true,
		"where do we go from here?":               true,
		"where do we start the server":            false,
		"where exactly is the vault path set":     false,
		// Asking about the code, in the words of somebody who works on it.
		"where exactly do we check the token?": false,
		"where do we set the vault path":       false,
	} {
		if got := asksPosition(task); got != want {
			t.Errorf("asksPosition(%q) = %v, want %v", task, got, want)
		}
	}
}
