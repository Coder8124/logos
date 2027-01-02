package contextpack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Coder8124/logos/internal/deadend"
	"github.com/Coder8124/logos/internal/index"
	"github.com/Coder8124/logos/internal/memory"
	"github.com/Coder8124/logos/internal/session"
)

func updatesVault(t *testing.T) *index.Index {
	t.Helper()
	ix, err := index.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	if err := memory.Init(ix.DB); err != nil {
		t.Fatal(err)
	}
	if err := session.Init(ix.DB); err != nil {
		t.Fatal(err)
	}
	return ix
}

func save(t *testing.T, ix *index.Index, host string, ago time.Duration, c session.Checkpoint) {
	t.Helper()
	saveIn(t, ix, "kestrel", host, ago, c)
}

func saveIn(t *testing.T, ix *index.Index, project, host string, ago time.Duration, c session.Checkpoint) {
	t.Helper()
	c.Project, c.Agent, c.HostSession, c.TS = project, "codex", host, time.Now().Add(-ago).Unix()
	if err := session.Commit(ix.DB, ix.Vault, &c); err != nil {
		t.Fatal(err)
	}
	// Commit names the file by the second it runs, and these share one.
	from := filepath.Join(ix.Vault, c.Slug+".md")
	to := filepath.Join(filepath.Dir(from), time.Unix(c.TS, 0).Format("20060102-150405")+"-codex.md")
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

func entryID(t *testing.T, ix *index.Index, kind session.EntryKind, text string) string {
	t.Helper()
	st, err := session.ReadStandings(ix.Vault, "kestrel", nil)
	if err != nil {
		t.Fatal(err)
	}
	s := st.Of(session.RefOf(kind, text))
	if s == nil {
		t.Fatalf("no entry for %q", text)
	}
	return s.ID
}

func resumed(t *testing.T, ix *index.Index) string {
	t.Helper()
	p, err := Build(ix, nil, "", Request{Task: "resume work on kestrel", Hint: "kestrel"})
	if err != nil {
		t.Fatal(err)
	}
	return p.Render()
}

const (
	oldCache = "Keep the cache in Redis, because two servers share it"
	newCache = "Keep the cache in process, because there is one server now"
	rowsQ    = "Why does the importer drop the last row?"
	edgeDead = "Caching at the edge, because the proxy strips the headers"
)

func TestResumeLeavesOutWhatALaterSessionSettledAndKeepsTheStoppingPlace(t *testing.T) {
	ix := updatesVault(t)
	save(t, ix, "conv-1", 48*time.Hour, session.Checkpoint{Task: "Speed up the importer", State: "Halfway through the importer",
		Next: "Profile the CSV reader", Decisions: []string{oldCache}, Questions: []string{rowsQ}, Failed: []string{edgeDead}})
	updates := []string{
		"replace " + entryID(t, ix, session.KindDecision, oldCache) + ": " + newCache,
		"close " + entryID(t, ix, session.KindQuestion, rowsQ) + ": the header was counted twice",
		"close " + entryID(t, ix, session.KindDeadEnd, edgeDead) + ": the proxy keeps them now",
	}
	save(t, ix, "conv-2", time.Hour, session.Checkpoint{Updates: updates})

	check := func(when string) {
		out := resumed(t, ix)
		for _, gone := range []string{"in Redis", "drop the last row", "at the edge"} {
			if strings.Contains(out, gone) {
				t.Errorf("%s: resume still hands over %q:\n%s", when, gone, out)
			}
		}
		for _, want := range []string{"Halfway through the importer", "Profile the CSV reader", "cache in process", "3 entries that later sessions replaced or closed left out"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: resume lacks %q:\n%s", when, want, out)
			}
		}
		if rs, err := deadend.Collect(ix.Vault, ix.DB, "kestrel"); err != nil || len(rs) != 0 {
			t.Errorf("%s: a closed dead end is still warned about: %v %v", when, rs, err)
		}
	}
	check("with the index")

	// The updates are lines in the checkpoints, so the index holds none of it.
	vault := ix.Vault
	ix.Close()
	if err := os.RemoveAll(filepath.Join(vault, ".logos")); err != nil {
		t.Fatal(err)
	}
	fresh, err := index.Open(vault)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fresh.Close() })
	if err := memory.Init(fresh.DB); err != nil {
		t.Fatal(err)
	}
	if err := session.Init(fresh.DB); err != nil {
		t.Fatal(err)
	}
	ix = fresh
	check("after deleting the index")
}

func TestResumeMarksAnEntryTwoSessionsDisagreeAbout(t *testing.T) {
	ix := updatesVault(t)
	save(t, ix, "conv-1", 48*time.Hour, session.Checkpoint{State: "started", Questions: []string{rowsQ}})
	save(t, ix, "conv-2", 24*time.Hour, session.Checkpoint{State: "more", Updates: []string{"close " + entryID(t, ix, session.KindQuestion, rowsQ) + ": fixed"}})
	save(t, ix, "conv-3", time.Hour, session.Checkpoint{State: "still broken", Questions: []string{rowsQ}})
	out := resumed(t, ix)
	if !strings.Contains(out, rowsQ) || !strings.Contains(out, "one session closed it and another still records it") {
		t.Errorf("the disagreement is not shown:\n%s", out)
	}
}

func TestSeveralUpdatesOnlyCheckpointsDoNotPushEarlierWorkOutOfResume(t *testing.T) {
	ix := updatesVault(t)
	save(t, ix, "conv-1", 72*time.Hour, session.Checkpoint{State: "first", Failed: []string{edgeDead}})
	save(t, ix, "conv-2", 48*time.Hour, session.Checkpoint{State: "Second state", Decisions: []string{oldCache}})
	id := entryID(t, ix, session.KindDecision, oldCache)
	for i := range 5 {
		save(t, ix, "conv-u"+string(rune('a'+i)), time.Duration(10-i)*time.Hour, session.Checkpoint{Updates: []string{"confirm " + id}})
	}
	out := resumed(t, ix)
	if !strings.Contains(out, "Second state") || !strings.Contains(out, "at the edge") {
		t.Errorf("earlier work was pushed out:\n%s", out)
	}
}

func TestAWorktreeThatOnlyUpdatedEntriesStillInheritsTheProjectsStoppingPlace(t *testing.T) {
	ix := updatesVault(t)
	save(t, ix, "conv-1", 48*time.Hour, session.Checkpoint{Task: "Speed up the importer", Next: "Profile the CSV reader", Decisions: []string{oldCache}})
	saveIn(t, ix, "kestrel/tree", "conv-2", time.Hour, session.Checkpoint{
		Updates: []string{"replace " + entryID(t, ix, session.KindDecision, oldCache) + ": " + newCache}})
	p, err := Build(ix, nil, "", Request{Task: "resume work on kestrel", Hint: "kestrel", Worktree: "tree"})
	if err != nil {
		t.Fatal(err)
	}
	out := p.Render()
	if !p.Inherited || !strings.Contains(out, "Profile the CSV reader") {
		t.Errorf("the project's stopping place is not inherited:\n%s", out)
	}
	if strings.Contains(out, "in Redis") || !strings.Contains(out, "cache in process") {
		t.Errorf("the worktree's own update is not counted:\n%s", out)
	}
}

const (
	pagesInRedis = "Store rendered invoice pages in Redis, because two servers share them"
	pagesOnDisk  = "Store rendered invoice pages on disk, because Redis filled up"
)

func TestADecisionRecordedByAnUpdateAfterTheStoppingPlaceIsHandedOver(t *testing.T) {
	ix := updatesVault(t)
	save(t, ix, "conv-1", 48*time.Hour, session.Checkpoint{State: "started", Decisions: []string{oldCache, pagesInRedis}})
	save(t, ix, "conv-2", time.Hour, session.Checkpoint{
		Updates: []string{"replace " + entryID(t, ix, session.KindDecision, oldCache) + ": " + pagesOnDisk}})
	if out := resumed(t, ix); !strings.Contains(out, pagesOnDisk) {
		t.Errorf("the newest decision was taken for one an older checkpoint overtook:\n%s", out)
	}
}

func TestADecisionConfirmedSinceALaterOneIsStillHandedOver(t *testing.T) {
	ix := updatesVault(t)
	save(t, ix, "conv-1", 72*time.Hour, session.Checkpoint{State: "started", Decisions: []string{pagesInRedis}})
	save(t, ix, "conv-2", 48*time.Hour, session.Checkpoint{State: "more", Decisions: []string{pagesOnDisk}})
	if out := resumed(t, ix); strings.Contains(out, pagesInRedis) {
		t.Fatalf("the later decision should have overtaken the first:\n%s", out)
	}
	save(t, ix, "conv-3", time.Hour, session.Checkpoint{Updates: []string{"confirm " + entryID(t, ix, session.KindDecision, pagesInRedis)}})
	if out := resumed(t, ix); !strings.Contains(out, pagesInRedis) {
		t.Errorf("a decision a session just confirmed is left out:\n%s", out)
	}
}

func TestAnUpdatesOnlyCheckpointDoesNotHideTheOpenWorkOfItsTask(t *testing.T) {
	ix := updatesVault(t)
	save(t, ix, "conv-1", 72*time.Hour, session.Checkpoint{Task: "Rework the invoice export", Next: "Write the PDF footer", Questions: []string{rowsQ}})
	save(t, ix, "conv-2", 48*time.Hour, session.Checkpoint{Task: "Speed up the importer", State: "halfway", Next: "Profile the CSV reader"})
	save(t, ix, "conv-3", time.Hour, session.Checkpoint{Task: "Rework the invoice export",
		Updates: []string{"close " + entryID(t, ix, session.KindQuestion, rowsQ) + ": fixed"}})
	if out := resumed(t, ix); !strings.Contains(out, "Write the PDF footer") {
		t.Errorf("the export's next step is gone:\n%s", out)
	}
}

func TestResumeDoesNotListNothingRuledOutAsADeadEndAnEarlierSessionHit(t *testing.T) {
	const nothing = "Nothing ruled out; no code changed"
	const tried = "caching pages in memory, because it went stale"
	ix := updatesVault(t)
	save(t, ix, "conv-1", 48*time.Hour, session.Checkpoint{State: "started", Failed: []string{nothing, tried}})
	save(t, ix, "conv-2", time.Hour, session.Checkpoint{State: "more"})
	out := resumed(t, ix)
	if strings.Contains(out, nothing) {
		t.Errorf("a line saying nothing was ruled out is listed as ruled out:\n%s", out)
	}
	if !strings.Contains(out, tried) {
		t.Errorf("the real dead end is gone:\n%s", out)
	}
}
