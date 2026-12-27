package ops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Coder8124/logos/internal/session"
)

func recallVault(t *testing.T, query string, compact bool) RecallResult {
	t.Helper()
	vault := t.TempDir()
	db := openIndexAt(t, vault)
	if err := session.Init(db); err != nil {
		t.Fatal(err)
	}
	c := &session.Checkpoint{Project: "kestrel", Agent: "codex", Task: "store",
		Decisions: []string{"Keep sessions in SQLite, because Redis needs a second server and nobody here wants to run one on a laptop"}}
	if err := session.Commit(db, vault, c); err != nil {
		t.Fatal(err)
	}
	r, err := Recall(db, RecallQuery{Query: query, Project: "kestrel", Shell: "logos", Vault: vault, Compact: compact})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRecallFindsADecisionThatWasOnlyEverInACheckpoint(t *testing.T) {
	r := recallVault(t, "why not redis for sessions", false)
	out := r.Text("No memories.")
	if r.Empty() || !strings.Contains(out, "nobody here wants to run one on a laptop") {
		t.Errorf("the recorded decision is missing:\n%s", out)
	}
	if strings.Contains(out, "No memories.") {
		t.Errorf("an answer was introduced as an empty one:\n%s", out)
	}
}

func TestACompactRecallCutsEntriesAndSaysHowToReadThem(t *testing.T) {
	out := recallVault(t, "why not redis for sessions", true).Text("No memories.")
	if strings.Contains(out, "laptop") || !strings.Contains(out, "without compact") {
		t.Errorf("want a cut line and the way to the rest:\n%s", out)
	}
}

func TestARecallNamesTheCheckpointFileItCouldNotRead(t *testing.T) {
	vault := t.TempDir()
	db := openIndexAt(t, vault)
	dir := filepath.Join(vault, session.CheckpointDir, "kestrel")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "20260101-100000-codex.md"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := Recall(db, RecallQuery{Query: "redis", Project: "kestrel", Shell: "logos", Vault: vault})
	if err != nil {
		t.Fatal(err)
	}
	if out := r.Text("No memories."); !strings.Contains(out, "20260101-100000-codex.md") {
		t.Errorf("a torn checkpoint was passed over in silence:\n%s", out)
	}
}

func TestAnEmptyRecallSaysCheckpointsWereSearchedToo(t *testing.T) {
	out := recallVault(t, "refund policy", false).Text("No memories.")
	if !strings.Contains(out, "No recorded decision") {
		t.Errorf("the reader cannot tell the checkpoints were looked at:\n%s", out)
	}
}

func TestRecallSaysWhenCheckpointsCouldNotBeSearched(t *testing.T) {
	vault := t.TempDir()
	db := openIndexAt(t, vault)
	// A file where the folder should be cannot be listed, for any user.
	if err := os.WriteFile(filepath.Join(vault, session.CheckpointDir), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := Recall(db, RecallQuery{Query: "redis", Project: "kestrel", Shell: "logos", Vault: vault})
	if err != nil {
		t.Fatal(err)
	}
	out := r.Text("No memories.")
	if !strings.Contains(out, "Checkpoints were not searched") || strings.Contains(out, "No recorded decision") {
		t.Errorf("a failed search read as an empty one:\n%s", out)
	}
}
