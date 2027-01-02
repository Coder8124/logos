package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Coder8124/logos/internal/activity"
	"github.com/Coder8124/logos/internal/session"
)

func TestTheReceiptSaysWhichQuotesWereTheUsers(t *testing.T) {
	const id = "1e72cd2e-0000-4000-8000-00000000abcd"
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	p := filepath.Join(home, ".claude", "projects", "-w-acme", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"user","sessionId":"` + id + `","cwd":"/w/acme","timestamp":"2026-01-02T10:00:00.000Z","message":{"role":"user","content":"no servers, ever"}}` + "\n"
	if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	s, proj := hostSessionFixture(t, "claude-code", activity.Event{
		Kind: activity.KindTool, Agent: "claude-code", Session: "1e72cd2e",
		Extra: map[string]any{"session_id": id},
	})
	out, err := s.checkpoint(map[string]any{"task": "pick a store", "decisions": []any{
		`Keep SQLite, because it ships | user: "no servers, ever"`,
		`Drop billing | user: "billing can go away"`}}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Kept the user's words behind 1 entry", "1 quote is not kept as the user's words", "billing can go away"} {
		if !strings.Contains(out, want) {
			t.Errorf("the receipt lacks %q:\n%s", want, out)
		}
	}
	cps, err := session.History(s.vault, proj, 1)
	if err != nil || len(cps) != 1 || len(cps[0].Words) != 1 || len(cps[0].Doubted) != 1 {
		t.Fatalf("%v: %+v", err, cps)
	}
}
