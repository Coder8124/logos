package mcpserver

import (
	"strings"
	"testing"

	"github.com/Coder8124/logos/internal/memory"
	"github.com/Coder8124/logos/internal/session"
)

func TestAnUpdateSentToTheCheckpointToolIsAppliedAndAnswered(t *testing.T) {
	c, vault := startAsync(t)
	const q = "Which carbon layup does the frame need?"
	if _, ok := call(t, c, 2, "checkpoint", map[string]any{"project": "kestrel-one", "task": "frame", "questions": []string{q}}); !ok {
		t.Fatal("the first checkpoint did not answer")
	}
	ref := session.RefOf(session.KindQuestion, q)
	st, err := session.ReadStandings(vault, "kestrel-one", nil)
	if err != nil || st.Of(ref) == nil {
		t.Fatalf("no entry: %v", err)
	}
	id := st.Of(ref).ID
	line, ok := call(t, c, 3, "checkpoint", map[string]any{"project": "kestrel-one",
		"updates": []string{"close " + id + ": four plies held", "close q-000000: nothing"}})
	if !ok || !strings.Contains(line, id+" closed") || !strings.Contains(line, "no entry has this ID") {
		t.Errorf("the reply does not say what happened:\n%s", line)
	}
	if st, err = session.ReadStandings(vault, "kestrel-one", nil); err != nil || !st.Of(ref).Retired() {
		t.Errorf("the question is still open: %v", err)
	}
}

// One conversation's checkpoints do not say what the user accepted, or what
// another conversation replaced since.
func TestResumingAConversationReadsWhatTheWholeProjectSaysOfItsDecisions(t *testing.T) {
	const redis, memo = "Keep sessions in Redis", "Keep sessions in memory"
	for _, accepted := range []bool{false, true} {
		s := workingSession(t)
		if accepted {
			if _, err := memory.Store(s.DB, nil, "", &memory.Memory{Text: redis, Project: "kestrel", Source: memory.SourceCheckpoints}); err != nil {
				t.Fatal(err)
			}
		}
		if err := session.Init(s.DB); err != nil {
			t.Fatal(err)
		}
		save := func(c session.Checkpoint) {
			t.Helper()
			c.Project, c.Agent = "kestrel", "codex"
			if err := session.Commit(s.DB, s.vault, &c); err != nil {
				t.Fatal(err)
			}
		}
		save(session.Checkpoint{Task: "fix checkout", Decisions: []string{redis}, HostSession: "one", TS: 1000})
		st, err := session.ReadStandings(s.vault, "kestrel", nil)
		if err != nil {
			t.Fatal(err)
		}
		id := st.Of(session.RefOf(session.KindDecision, redis)).ID
		save(session.Checkpoint{Updates: []string{"replace " + id + ": " + memo}, HostSession: "two", TS: 2000})
		out, err := s.resumeConversation("kestrel", "one")
		if err != nil {
			t.Fatal(err)
		}
		want := "- " + redis + " — replaced by "
		if accepted {
			want = "- " + redis + " — disputed with "
		}
		if !strings.Contains(out, want) || !strings.Contains(out, memo) {
			t.Errorf("accepted %v: the resume lacks %q:\n%s", accepted, want, out)
		}
	}
}

func TestResumingAConversationSaysWhenTheProjectsEntriesCannotBeRead(t *testing.T) {
	s := workingSession(t)
	if err := session.Init(s.DB); err != nil {
		t.Fatal(err)
	}
	c := session.Checkpoint{Project: "kestrel", Agent: "codex", Task: "fix checkout", Decisions: []string{"Ship weekly"}, HostSession: "one", TS: 1000}
	if err := session.Commit(s.DB, s.vault, &c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("DROP TABLE memories"); err != nil {
		t.Fatal(err)
	}
	out, err := s.resumeConversation("kestrel", "one")
	if err != nil || !strings.Contains(out, "Ship weekly") || !strings.Contains(out, "Could not work out") {
		t.Errorf("the resume does not say what it could not read (%v):\n%s", err, out)
	}
}
