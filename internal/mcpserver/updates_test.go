package mcpserver

import (
	"strings"
	"testing"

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
