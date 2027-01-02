package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Coder8124/logos/internal/entries"
	"github.com/Coder8124/logos/internal/index"
	"github.com/Coder8124/logos/internal/memory"
	"github.com/Coder8124/logos/internal/session"
)

// oldEntries is a project of n decisions one session recorded a month ago,
// with the test standing in its folder.
func oldEntries(t *testing.T, n int) (ix *index.Index, project string) {
	t.Helper()
	repo, vault, db := editRepo(t)
	if err := memory.Init(db); err != nil {
		t.Fatal(err)
	}
	memory.SetVault(db, vault)
	t.Cleanup(func() { memory.SetVault(db, "") })
	project = projectFor(repo)
	c := session.Checkpoint{Project: project, Agent: "codex", Task: "cache", Next: "go on", TS: time.Now().AddDate(0, 0, -30).Unix()}
	for i := range n {
		c.Decisions = append(c.Decisions, fmt.Sprintf("Setting number%d stays on, because reason%d", i, i))
	}
	if err := session.Commit(db, vault, &c); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	was := keyboard
	t.Cleanup(func() { keyboard = was })
	return &index.Index{Vault: vault, DB: db}, project
}

func waiting(t *testing.T, ix *index.Index, project string) int {
	t.Helper()
	st, err := entries.Standings(ix.DB, ix.Vault, project)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries.Old(st, time.Now()))
}

func TestReviewOldKeepsWhatWasAnsweredBeforeQuitting(t *testing.T) {
	ix, project := oldEntries(t, 12)
	keyboard = keysOf("k\nc\ns\nwhat\nq\n")
	var err error
	out := captureStdout(t, func() { err = runReviewOld(ix, false) })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"12 old entries", "1 kept, 1 closed, 1 skipped, 7 not reached", "10 still wait"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
	if n := waiting(t, ix, project); n != 10 {
		t.Errorf("%d wait after one keep and one close, want 10", n)
	}
	b, err := os.ReadFile(filepath.Join(ix.Vault, "sessions", project, session.ReviewedFile))
	if err != nil || strings.Count(string(b), "\n- ") != 3 {
		t.Errorf("want three answers in the vault (%v):\n%s", err, b)
	}
}

func TestReviewOldListAsksNothingAndChangesNothing(t *testing.T) {
	ix, project := oldEntries(t, 12)
	keyboard = keysOf("c\nc\nc\n")
	var err error
	out := captureStdout(t, func() { err = runReviewOld(ix, true) })
	if err != nil || strings.Contains(out, "[k]eep") || strings.Count(out, "last recorded") != 10 || !strings.Contains(out, "suggest close <id>: <reason>") {
		t.Errorf("err %v:\n%s", err, out)
	}
	if n := waiting(t, ix, project); n != 12 {
		t.Errorf("%d wait after a list, want 12", n)
	}
}

func TestReviewOldStopsWhenAnAnswerCannotBeSaved(t *testing.T) {
	ix, project := oldEntries(t, 3)
	// A folder where the file goes: no write to it can succeed.
	if err := os.MkdirAll(filepath.Join(ix.Vault, "sessions", project, session.ReviewedFile), 0o700); err != nil {
		t.Fatal(err)
	}
	st := session.StandingsOf([]session.Checkpoint{{Decisions: []string{"a", "b"}, Slug: "s", TS: 1}}, nil)
	n, err := reviewOld(keysOf("k\nk\n"), st, st.All(), ix.Vault, project)
	if err == nil || n.kept != 0 {
		t.Errorf("counted %d kept with err %v", n.kept, err)
	}
}

func TestReviewListWithoutOldIsRefusedAndDoesNothing(t *testing.T) {
	if err := runReview([]string{"--list"}); err == nil || !strings.Contains(err.Error(), "--old") {
		t.Errorf("err = %v", err)
	}
}

// The entries of a linked worktree are in the batch, so closing one has to
// reach the memory it became there.
func TestClosingAWorktreesDecisionTakesItOutOfRecall(t *testing.T) {
	ix, project := oldEntries(t, 0)
	const text = "Sessions live in cookies, because tokens cannot be revoked"
	wt := project + "/login"
	c := session.Checkpoint{Project: wt, Agent: "codex", Task: "login", Decisions: []string{text}, TS: time.Now().AddDate(0, 0, -30).Unix()}
	if err := session.Commit(ix.DB, ix.Vault, &c); err != nil {
		t.Fatal(err)
	}
	m := memory.Memory{Text: text, Kind: memory.Context, Project: wt, Source: memory.SourceCheckpoints, Salience: 0.7, Quarantined: true}
	if _, err := memory.Store(ix.DB, nil, "", &m); err != nil {
		t.Fatal(err)
	}
	pending, err := memory.Pending(ix.DB)
	if err != nil || len(pending) != 1 {
		t.Fatalf("%d pending (%v), want 1", len(pending), err)
	}
	// By the review switch: what the user accepted does not wait for an answer.
	if err := memory.AcceptAuto(ix.DB, pending[0].ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	keyboard = keysOf("c\n")
	out := captureStdout(t, func() { err = runReviewOld(ix, false) })
	if err != nil || !strings.Contains(out, "0 kept, 1 closed") {
		t.Fatalf("err %v:\n%s", err, out)
	}
	mems, err := memory.AllInProject(ix.DB, wt)
	if err != nil || len(mems) != 1 || mems[0].Pin != memory.PinNever {
		t.Errorf("still recalled after the user closed it: %+v (%v)\n%s", mems, err, out)
	}
	if strings.Count(out, "1 promoted decision closed") != 1 {
		t.Errorf("the reply does not say so once:\n%s", out)
	}
}
