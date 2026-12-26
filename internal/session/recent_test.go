package session

import (
	"strings"
	"testing"

	"github.com/Coder8124/logos/internal/gitstate"
)

func TestRecentProjectsAreNewestFirstAndAWorktreeCountsForItsProject(t *testing.T) {
	vault := t.TempDir()
	for _, c := range []*Checkpoint{
		{Project: "alpha", Task: "old alpha work", TS: 1000},
		{Project: "beta", Task: "beta work", TS: 2000},
		{Project: "alpha/fix-auth", Task: "in the worktree", TS: 3000, Git: gitstate.State{Branch: "main", Commit: "abc1234", Root: "/src/alpha"}},
	} {
		commitIn(t, vault, c)
	}
	got, err := RecentProjects(vault)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "alpha" || got[1].Name != "beta" {
		t.Fatalf("got %+v, want alpha then beta", got)
	}
	if got[0].Latest.Task != "in the worktree" || got[0].Latest.Git.Root != "/src/alpha" {
		t.Errorf("alpha's latest is %+v, want its worktree's checkpoint and folder", got[0].Latest)
	}
}

func TestAProjectLineCannotCarryATerminalEscape(t *testing.T) {
	l := ProjectLine(RecentProject{Name: "shop", Latest: Checkpoint{Task: "fix\n\x1b[2Jcart", TS: 1}})
	if strings.ContainsAny(l, "\x1b\n") || !strings.Contains(l, "shop") {
		t.Errorf("unsafe row %q", l)
	}
}
