package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Coder8124/logos/internal/gitstate"
	"github.com/Coder8124/logos/internal/session"
)

// awayFromKestrel stands the test at a terminal in a folder with no history,
// with one other project checkpointed from a folder that exists.
func awayFromKestrel(t *testing.T) (vault, kestrel string) {
	t.Helper()
	vault = standIn(t, "scratch")
	t.Setenv("LOGOS_HOOK", "")
	t.Setenv("LOGOS_EMBED", "off")
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	atTerminal(t, true)
	onPath(t)
	kestrel = filepath.Join(t.TempDir(), "Kestrel")
	if err := os.Mkdir(kestrel, 0o755); err != nil {
		t.Fatal(err)
	}
	commitConversation(t, vault, &session.Checkpoint{
		Project: "Kestrel", Task: "tune the hover", Next: "land it", HostSession: "abc123",
		Git: gitstate.State{Branch: "main", Commit: "abc1234", Root: kestrel},
	})
	return vault, kestrel
}

func TestABareResumeInAFolderWithNoHistoryAsksWhichProject(t *testing.T) {
	awayFromKestrel(t)
	shown := keys(t, choose(1), choose(1))
	out := captureStdout(t, func() {
		if err := runResume(nil); err != nil {
			t.Fatal(err)
		}
	})
	if len(*shown) != 2 {
		t.Fatalf("%d menus, want the project then its conversations", len(*shown))
	}
	if r := (*shown)[0].rows; !strings.HasPrefix(r[0], "scratch ") || !strings.Contains(r[1], "tune the hover") || (*shown)[0].sel != 0 {
		t.Errorf("project rows %q, want this folder first and preselected", r)
	}
	if !strings.Contains(out, "Resuming kestrel, not scratch.") || !strings.Contains(out, "land it") {
		t.Errorf("the chosen project was not named and resumed:\n%s", out)
	}
}

func TestEnterInTheProjectPickerStillResumesThisFolder(t *testing.T) {
	awayFromKestrel(t)
	keys(t, choose(0))
	out := captureStdout(t, func() {
		if err := runResume(nil); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, `nothing recorded for "scratch"`) {
		t.Errorf("got:\n%s", out)
	}
}

func TestCancellingTheProjectPickerResumesNothing(t *testing.T) {
	awayFromKestrel(t)
	keys(t, press(cancelled))
	out := captureStdout(t, func() {
		if err := runResume(nil); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "Nothing resumed") || strings.Contains(out, "land it") {
		t.Errorf("got:\n%s", out)
	}
}

func TestResumeNeverAsksWhichProjectOfAHookAScriptOrANamedProject(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		set  func(t *testing.T)
	}{
		{"hook", nil, func(t *testing.T) { t.Setenv("LOGOS_HOOK", "1") }},
		{"pipe", nil, func(t *testing.T) { atTerminal(t, false) }},
		{"json", []string{"--json"}, func(*testing.T) {}},
		{"typed", []string{"scratch"}, func(*testing.T) {}},
		{"LOGOS_PROJECT", nil, func(t *testing.T) { t.Setenv("LOGOS_PROJECT", "scratch") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			awayFromKestrel(t)
			c.set(t)
			shown := keys(t)
			captureStdout(t, func() {
				if err := runResume(c.args); err != nil {
					t.Fatal(err)
				}
			})
			if len(*shown) != 0 {
				t.Errorf("asked %q", (*shown)[0].title)
			}
		})
	}
}

func TestResumeInAFolderWithHistoryIsNotAskedWhichProject(t *testing.T) {
	vault, _ := awayFromKestrel(t)
	commitConversation(t, vault, &session.Checkpoint{Project: "scratch", Task: "here", HostSession: "def456"})
	shown := keys(t, choose(0))
	captureStdout(t, func() {
		if err := runResume(nil); err != nil {
			t.Fatal(err)
		}
	})
	if len(*shown) != 1 || !strings.Contains((*shown)[0].title, "conversation") {
		t.Errorf("menus %+v, want only the conversations", *shown)
	}
}

// recorded is a source that keeps the arguments it was run with.
func recorded(from, dir string, got map[string][]string) importSource {
	return importSource{from: from, dir: dir, run: func(a []string) error { got[from+dir] = a; return nil }}
}

func TestImportingForAnotherProjectReadsThatProjectsOwnFolder(t *testing.T) {
	_, kestrel := awayFromKestrel(t)
	keys(t, choose(2))
	target, ok, err := chooseImportProject([]importSource{{from: claudeMDSource}, {from: "transcripts"}})
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	rules, err := target.args(importSource{from: claudeMDSource}, []string{"--yes"})
	if want := []string{"--yes", "--project", "Kestrel", "--dir", kestrel}; err != nil || !slices.Equal(rules, want) {
		t.Errorf("rules run with %q (%v), want %q", rules, err, want)
	}
	store, err := target.args(importSource{from: "transcripts"}, nil)
	if want := []string{"--project", "Kestrel"}; err != nil || !slices.Equal(store, want) {
		t.Errorf("transcripts run with %q (%v), want %q", store, err, want)
	}
}

// Filing this folder's CLAUDE.md under a project whose folder is gone would
// put one project's rules in another's.
func TestAProjectWithNoKnownFolderSkipsTheSourcesThatReadOne(t *testing.T) {
	_, kestrel := awayFromKestrel(t)
	if err := os.Remove(kestrel); err != nil {
		t.Fatal(err)
	}
	keys(t, choose(1))
	target, ok, err := chooseImportProject([]importSource{{from: claudeMDSource}})
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got, err := target.args(importSource{from: claudeMDSource}, nil); err == nil || !strings.Contains(err.Error(), "--dir") {
		t.Errorf("ran with %q, %v; want it skipped with the way to name a folder", got, err)
	}
}

func TestTheImportMenuDefaultsToThisFoldersProjectAndCanTakeEveryProject(t *testing.T) {
	awayFromKestrel(t)
	for row, want := range [][]string{{"--project", "scratch"}, nil} {
		shown := keys(t, choose(row))
		target, _, err := chooseImportProject([]importSource{{from: claudeMemSource}})
		if err != nil {
			t.Fatal(err)
		}
		if (*shown)[0].sel != 0 {
			t.Error("this folder's project is not preselected")
		}
		if got, err := target.args(importSource{from: claudeMemSource}, nil); err != nil || !slices.Equal(got, want) {
			t.Errorf("row %d runs with %q (%v), want %q", row, got, err, want)
		}
	}
}

func TestAFolderNamedInTheImportMenuIsNotAskedForAProject(t *testing.T) {
	awayFromKestrel(t)
	shown := keys(t)
	if target, ok, err := chooseImportProject([]importSource{recorded(claudeMDSource, "/x", nil)}); err != nil || !ok || target.project != "" {
		t.Errorf("got %+v ok=%v err=%v", target, ok, err)
	}
	if len(*shown) != 0 {
		t.Error("asked for a project the folder already answers")
	}
}

func TestCancellingTheProjectQuestionImportsNothing(t *testing.T) {
	awayFromKestrel(t)
	if err := os.WriteFile("CLAUDE.md", []byte("- always run the tests first\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	asked := 0
	was := pickOnTerminal
	pickOnTerminal = func(m menu) (int, pick, int, error) {
		if m.checked != nil {
			m.checked[1] = true
			return 0, picked, 0, nil
		}
		asked++
		return 0, cancelled, 0, nil
	}
	t.Cleanup(func() { pickOnTerminal = was })
	out := captureStdout(t, func() {
		if err := runImport([]string{"--yes"}); err != nil {
			t.Fatal(err)
		}
	})
	if asked != 1 || !strings.Contains(out, "Nothing imported") || strings.Contains(out, "always run") {
		t.Errorf("asked %d times:\n%s", asked, out)
	}
}

func TestAnotherToolsSpellingOfAProjectIsTheSameProject(t *testing.T) {
	if !projectMatches("/src/My App", "my-app") || !projectMatches("Shop", "shop") {
		t.Error("a project named as the vault files it did not match its folder's name")
	}
	if projectMatches("shop-api", "shop") || projectMatches("", "shop") || projectMatches("shop", "") {
		t.Error("matched a different project")
	}
}

func TestAProjectInsideARepositoryDoesNotOfferTheWholeRepositorysFolder(t *testing.T) {
	_, kestrel := awayFromKestrel(t)
	part := session.RecentProject{Name: "hover", Latest: session.Checkpoint{Git: gitstate.State{Root: kestrel}}}
	if dir := projectFolder(part); dir != "" {
		t.Errorf("offered %s, which is kestrel's", dir)
	}
}
