package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Coder8124/logos/internal/memory"
)

const deployNote = "---\ntitle: Deploys\ntype: note\ntags: [ops, api]\npermalink: ops/deploys\n---\n\n# Deploys\n\nSome prose about deploys.\n\n" +
	"## Observations\n- [decision] Ship from main only #release #ops (agreed in March)\n" +
	"- [preference] Ask before a Friday release #ops\n" +
	"- [gotcha] The first deploy after a rename\n  fails, see #412\n" +
	"- plain item with a tag #cache\n" +
	"- plain item without one\n" +
	"- [ ] a task #todo\n- [x] a done task\n- [docs](https://example.com) #link\n" +
	"```\n- [fact] inside a code block\n```\n\n" +
	"## Relations\n- depends_on [[Build]]\n- [[Release Notes]]\n"

func storeAccepted(t *testing.T, ms ...memory.Memory) {
	t.Helper()
	ix, err := openEvents()
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if err := memory.Init(ix.DB); err != nil {
		t.Fatal(err)
	}
	for i := range ms {
		if _, err := memory.Store(ix.DB, nil, "", &ms[i]); err != nil {
			t.Fatal(err)
		}
	}
}

func exportTo(t *testing.T, dir string, extra ...string) (string, error) {
	t.Helper()
	var err error
	out := captureStdout(t, func() {
		err = runExport(append([]string{"--to", "basic-memory", "--dir", dir}, extra...))
	})
	return out, err
}

func TestImportingBasicMemoryQueuesItsObservationsAndNothingElse(t *testing.T) {
	standInRules(t, map[string]string{
		"~/basic-memory/ops/deploys.md":     deployNote,
		"~/basic-memory/diary.md":           "Only prose here.\n",
		"~/basic-memory/.trash/old.md":      "- [fact] thrown away\n",
		"~/basic-memory/broken.md":          "---\ntitle: [unclosed\n---\n- [fact] x\n",
		"~/basic-memory/ops/no-header.md":   "- [person] Sam owns billing\n",
		"~/basic-memory/ops/not-a-note.txt": "- [fact] not markdown\n",
	})
	out := importRules(t, basicMemorySource)

	got := pendingFrom(t, basicMemorySource)
	want := []string{
		"Deploys: Ask before a Friday release",
		"Deploys: Ship from main only #release #ops (agreed in March)",
		"Deploys: The first deploy after a rename fails, see #412",
		"Deploys: plain item with a tag",
		"no-header: Sam owns billing",
	}
	if !slices.Equal(texts(got), want) {
		t.Errorf("queued %q\nwant %q", texts(got), want)
	}
	for _, m := range got {
		if m.Project != "" {
			t.Errorf("%q was filed under %q, a project its folder never named", m.Text, m.Project)
		}
		if strings.Contains(m.Text, "Friday") && m.Kind != memory.Preference || strings.Contains(m.Text, "Sam") && m.Kind != memory.Person {
			t.Errorf("%q lost its category: %s", m.Text, m.Kind)
		}
	}
	for _, say := range []string{"Left out 1 note with no observations", "broken.md: its frontmatter could not be read", "Imported 5, skipped 0", "for every project"} {
		if !strings.Contains(out, say) {
			t.Errorf("the report does not say %q:\n%s", say, out)
		}
	}
}

func TestAMissingBasicMemoryFolderIsAnErrorThatNamesIt(t *testing.T) {
	standInRules(t, nil)
	err := runImport([]string{"--from", basicMemorySource, "--yes"})
	if err == nil || !strings.Contains(err.Error(), "basic-memory") || !strings.Contains(err.Error(), "--dir") {
		t.Errorf("got %v", err)
	}
}

func TestExportWritesANotePerProjectAndLeavesOutWhatNobodyAccepted(t *testing.T) {
	standInRules(t, map[string]string{"CLAUDE.md": "- Not accepted yet.\n"})
	importRules(t, "claude-md")
	storeAccepted(t,
		memory.Memory{Text: "The API times out at 30s", Kind: memory.Fact, Project: "shop", Source: "mcp", Confidence: 0.9},
		memory.Memory{Text: "Prefer small PRs", Kind: memory.Preference, Source: "mcp", Confidence: 0.9},
		memory.Memory{Text: "Deploys: ship from main", Kind: memory.Fact, Project: "shop", Source: basicMemorySource, Confidence: 0.6},
	)
	dir := filepath.Join(t.TempDir(), "bm")

	if out, err := exportTo(t, dir, "--dry-run"); err != nil || !strings.Contains(out, "2 memories would be exported in 2 notes. Nothing was written.") {
		t.Errorf("dry run: %v\n%s", err, out)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("a dry run made the folder: %v", err)
	}
	out, err := exportTo(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, say := range []string{"Exported 2 memories in 2 notes", "Left out 1 still waiting", "Left out 1 that came from Basic Memory"} {
		if !strings.Contains(out, say) {
			t.Errorf("the report does not say %q:\n%s", say, out)
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "logos", "shop.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(raw), "## Observations\n\n- [fact] The API times out at 30s\n") {
		t.Errorf("shop.md is not that one observation:\n%s", raw)
	}
}

// Someone else's tool edits these notes, so what is in one may exist nowhere
// else. It is replaced when asked, and an unchanged one is not a conflict.
func TestExportNeverReplacesANoteThatChangedUnlessForced(t *testing.T) {
	standInRules(t, nil)
	storeAccepted(t, memory.Memory{Text: "The API times out at 30s", Kind: memory.Fact, Project: "shop", Source: "mcp", Confidence: 0.9})
	dir := t.TempDir()
	if _, err := exportTo(t, dir); err != nil {
		t.Fatal(err)
	}
	if out, err := exportTo(t, dir); err != nil || !strings.Contains(out, "1 note was already up to date") {
		t.Errorf("a second export: %v\n%s", err, out)
	}
	path := filepath.Join(dir, "logos", "shop.md")
	if err := os.WriteFile(path, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := exportTo(t, dir); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Errorf("an edited note was not reported: %v", err)
	}
	if raw, _ := os.ReadFile(path); string(raw) != "mine" {
		t.Errorf("an edited note was replaced without --force:\n%s", raw)
	}
	if _, err := exportTo(t, dir, "--force"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), "30s") {
		t.Errorf("--force did not replace the note:\n%s", raw)
	}
}

func TestImportingAnExportBackAddsNothing(t *testing.T) {
	standInRules(t, nil)
	storeAccepted(t,
		memory.Memory{Text: "Tag  releases with #release and see [[Build]] <!-- ok -->", Kind: memory.Context, Project: "shop", Source: "mcp", Confidence: 0.9},
		memory.Memory{Text: "[ ] is how a task is written", Kind: memory.Fact, Source: "mcp", Confidence: 0.9},
	)
	dir := t.TempDir()
	if _, err := exportTo(t, dir); err != nil {
		t.Fatal(err)
	}
	if out := importRules(t, basicMemorySource, "--dir", dir); !strings.Contains(out, "Imported 0, skipped 2 (already present)") {
		t.Errorf("a round trip was not recognised:\n%s", out)
	}
}

func TestAnExportImportedIntoAnotherVaultKeepsEachProjectAndKind(t *testing.T) {
	standInRules(t, nil)
	storeAccepted(t, memory.Memory{Text: "Prefer small PRs", Kind: memory.Preference, Project: "shop", Source: "mcp", Confidence: 0.9})
	dir := t.TempDir()
	if _, err := exportTo(t, dir); err != nil {
		t.Fatal(err)
	}
	standInRules(t, nil)
	importRules(t, basicMemorySource, "--dir", dir)
	got := pendingFrom(t, basicMemorySource)
	if len(got) != 1 || got[0].Text != "Prefer small PRs" || got[0].Project != "shop" || got[0].Kind != memory.Preference {
		t.Errorf("got %+v", got)
	}
}

func TestExportIntoTheVaultIsRefused(t *testing.T) {
	vaultDir := standInRules(t, nil)
	if _, err := exportTo(t, filepath.Join(vaultDir, "new", "folder")); err == nil || !strings.Contains(err.Error(), "inside the Logos vault") {
		t.Errorf("got %v", err)
	}
}

func TestEveryProjectGetsAFileOfItsOwnInsideTheExportFolder(t *testing.T) {
	names := noteNames([]string{"", "../etc/x", "API", "a b", "a-b", "api", "every-project"})
	seen := map[string]bool{}
	for p, n := range names {
		if low := strings.ToLower(n); seen[low] {
			t.Errorf("%q shares the file %q", p, n)
		} else {
			seen[low] = true
		}
		if n == "" || strings.ContainsAny(n, `/\`) || strings.HasPrefix(n, ".") {
			t.Errorf("%q became the file name %q", p, n)
		}
	}
}

func TestExportWithoutAKnownDestinationPrintsUsage(t *testing.T) {
	if err := run("export", []string{"--to", "notion"}); err == nil || !strings.Contains(err.Error(), "--to basic-memory") {
		t.Errorf("got %v", err)
	}
	if err := run("export", []string{"--to", "basic-memory", "--forse"}); err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Errorf("a mistyped flag ran the export: %v", err)
	}
}

func TestAnExcludedMemoryIsNotExported(t *testing.T) {
	standInRules(t, nil)
	storeAccepted(t,
		memory.Memory{Text: "The API times out at 30s", Kind: memory.Fact, Project: "shop", Source: "mcp", Confidence: 0.9},
		memory.Memory{Text: "Keep this one here", Kind: memory.Fact, Project: "shop", Source: "mcp", Confidence: 0.9},
	)
	captureStdout(t, func() {
		if err := run("memory", []string{"exclude", "2"}); err != nil {
			t.Fatal(err)
		}
	})
	dir := t.TempDir()
	out, err := exportTo(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "logos", "shop.md"))
	if strings.Contains(string(raw), "Keep this one") || !strings.Contains(string(raw), "30s") || !strings.Contains(out, "Left out 1 you excluded") {
		t.Errorf("report:\n%s\nnote:\n%s", out, raw)
	}
}

func TestExportAfterDeletingTheIndexStillHasEveryMemory(t *testing.T) {
	vaultDir := standInRules(t, nil)
	captureStdout(t, func() {
		if err := run("memory", []string{"add", "The API times out at 30s", "--project", "shop"}); err != nil {
			t.Fatal(err)
		}
	})
	if err := os.RemoveAll(filepath.Join(vaultDir, ".logos")); err != nil {
		t.Fatal(err)
	}
	if out, err := exportTo(t, t.TempDir()); err != nil || !strings.Contains(out, "Exported 1 memory in 1 note") {
		t.Errorf("err=%v\n%s", err, out)
	}
}

func TestExportingAProjectNobodyHasIsAnErrorNotAnEmptySuccess(t *testing.T) {
	standInRules(t, nil)
	storeAccepted(t, memory.Memory{Text: "The API times out at 30s", Kind: memory.Fact, Project: "shop", Source: "mcp", Confidence: 0.9})
	if _, err := exportTo(t, t.TempDir(), "--project", "shpo"); err == nil || !strings.Contains(err.Error(), "shpo") {
		t.Errorf("got %v", err)
	}
	if _, err := exportTo(t, t.TempDir(), "--project", "shop"); err != nil {
		t.Errorf("a real project was refused: %v", err)
	}
}
