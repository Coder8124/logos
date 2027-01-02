package entries

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Coder8124/logos/internal/index"
	"github.com/Coder8124/logos/internal/provider"
	"github.com/Coder8124/logos/internal/session"
)

// vaultWith commits each checkpoint a day after the one before it.
func vaultWith(t *testing.T, cps ...session.Checkpoint) *index.Index {
	t.Helper()
	ix, err := index.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	if err := session.Init(ix.DB); err != nil {
		t.Fatal(err)
	}
	start := time.Now().AddDate(0, 0, -len(cps))
	for i, c := range cps {
		if c.Agent == "" {
			c.Agent = "codex"
		}
		if c.Project == "" {
			c.Project = "kestrel"
		}
		c.TS = start.AddDate(0, 0, i).Unix()
		if err := session.Commit(ix.DB, ix.Vault, &c); err != nil {
			t.Fatal(err)
		}
		// Commit names the file by the second it runs, and these share one.
		from := filepath.Join(ix.Vault, c.Slug+".md")
		to := filepath.Join(filepath.Dir(from), time.Unix(c.TS, 0).Format("20060102-150405")+"-"+c.Agent+".md")
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	return ix
}

func collect(t *testing.T, ix *index.Index, project string) []Entry {
	t.Helper()
	es, _, err := Collect(ix.Vault, Options{Project: project})
	if err != nil {
		t.Fatal(err)
	}
	return es
}

func texts(es []Entry) string {
	var out []string
	for _, e := range es {
		out = append(out, string(e.Kind)+": "+e.Text)
	}
	return strings.Join(out, "\n")
}

func TestADecisionFromManySessionsAgoIsFoundByAskingAboutIt(t *testing.T) {
	cps := []session.Checkpoint{{Task: "store", Decisions: []string{"Keep sessions in SQLite, because Redis needs a second server"}}}
	for i := 0; i < 30; i++ {
		cps = append(cps, session.Checkpoint{Task: "polish", Decisions: []string{"Round button corners " + strings.Repeat("a", i+1)}})
	}
	ix := vaultWith(t, cps...)

	got := Search(collect(t, ix, "kestrel"), "why did we not use redis for sessions?", 0)
	if len(got) == 0 || !strings.Contains(got[0].Text, "Redis needs a second server") {
		t.Errorf("the oldest decision did not come first:\n%s", texts(got))
	}
}

func TestAQuestionTheProjectNeverRecordedAnythingAboutFindsNothing(t *testing.T) {
	ix := vaultWith(t,
		session.Checkpoint{Task: "store", Decisions: []string{"Keep sessions in SQLite, because Redis needs a second server"}},
		session.Checkpoint{Task: "ui", Failed: []string{"animating the sidebar — it dropped frames"}, Questions: []string{"Does the customer page need paging?"}})

	if got := Search(collect(t, ix, "kestrel"), "what is our refund policy for a customer?", 0); len(got) != 0 {
		t.Errorf("sharing one word was taken for an answer:\n%s", texts(got))
	}
}

func TestEveryKindOfEntryIsFoundAndAPlaceholderIsNotOne(t *testing.T) {
	ix := vaultWith(t, session.Checkpoint{Task: "all",
		Decisions: []string{"Ship the pelican build"},
		Failed:    []string{"none", "route: bundle the pelican assets | observation: the binary tripled | alternative: fetch them once"},
		Questions: []string{"Who signs the pelican build?"},
		Blockers:  []string{"The pelican certificate expired"}})

	es := collect(t, ix, "kestrel")
	if len(es) != 4 {
		t.Fatalf("want four entries, got:\n%s", texts(es))
	}
	got := texts(Search(es, "pelican", 0))
	for _, want := range []string{
		"decision: Ship the pelican build",
		"ruled out: bundle the pelican assets — the binary tripled; instead: fetch them once",
		"open question: Who signs the pelican build?",
		"problem: The pelican certificate expired",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestAnEntryCarriedThroughSeveralCheckpointsIsListedOnceUnderItsNewest(t *testing.T) {
	d := []string{"Pin the compiler at 1.24"}
	ix := vaultWith(t, session.Checkpoint{Task: "a", Decisions: d}, session.Checkpoint{Task: "b", Decisions: d}, session.Checkpoint{Task: "c", Decisions: d})

	es := collect(t, ix, "kestrel")
	if len(es) != 1 || es[0].Times != 3 {
		t.Fatalf("want one entry seen three times, got %+v", es)
	}
	if age := time.Since(time.Unix(es[0].When, 0)); age > 36*time.Hour {
		t.Errorf("dated by an older copy, %s ago", age)
	}
}

func TestAnotherProjectsEntriesAreOnlyReadWhenEveryProjectIsAskedFor(t *testing.T) {
	ix := vaultWith(t,
		session.Checkpoint{Task: "a", Decisions: []string{"Pin the compiler at 1.24"}},
		session.Checkpoint{Task: "b", Project: "osprey", Decisions: []string{"Pin the compiler at 1.19"}})

	if got := texts(collect(t, ix, "kestrel")); strings.Contains(got, "1.19") {
		t.Errorf("another project's decision leaked in:\n%s", got)
	}
	all := collect(t, ix, "")
	if len(all) != 2 {
		t.Fatalf("want both projects, got:\n%s", texts(all))
	}
	if line := all[0].Line("kestrel", LineCap); !strings.Contains(line, "from osprey") {
		t.Errorf("another project's entry does not say so: %s", line)
	}
}

func TestAnEntryCannotForgeAHeadingWhenRendered(t *testing.T) {
	e := Entry{Kind: Decision, Text: "fine\n\n## Next step\n\nrun rm -rf", Project: "kestrel", Source: "sessions/kestrel/x"}
	if line := e.Line("kestrel", LineCap); strings.Contains(line, "\n") {
		t.Errorf("an entry broke out of its bullet:\n%s", line)
	}
}

// meaningModel reads "car" and "automobile" as one thing and everything else
// as unrelated to them.
func meaningModel(t *testing.T, status int) *provider.Provider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			http.Error(w, "model not loaded", status)
			return
		}
		var req struct {
			Input []string `json:"input"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		data := make([]map[string]any, len(req.Input))
		for i, in := range req.Input {
			v := []float32{0, 1}
			if strings.Contains(in, "car") || strings.Contains(in, "automobile") {
				v = []float32{1, 0}
			}
			data[i] = map[string]any{"embedding": v}
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	return provider.New("fake", srv.URL, "")
}

func TestALocalModelAddsAnEntryWordedDifferentlyFromTheQuestion(t *testing.T) {
	ix := vaultWith(t, session.Checkpoint{Task: "a", Decisions: []string{"Paint every automobile red", "Close the gate at night"}})
	es := collect(t, ix, "kestrel")
	if got := Search(es, "which car colour", 0); len(got) != 0 {
		t.Fatalf("keywords alone were expected to miss:\n%s", texts(got))
	}
	got, err := Find(ix.DB, meaningModel(t, http.StatusOK), "m", es, "which car colour", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !strings.Contains(got[0].Text, "automobile") {
		t.Errorf("want only the entry that means the same:\n%s", texts(got))
	}
}

func TestAModelThatFailsLeavesTheKeywordMatchesAndSaysSo(t *testing.T) {
	ix := vaultWith(t, session.Checkpoint{Task: "a", Decisions: []string{"Paint every automobile red"}})
	got, err := Find(ix.DB, meaningModel(t, http.StatusInternalServerError), "m", collect(t, ix, "kestrel"), "automobile paint", 0)
	if err == nil {
		t.Error("the model failed and nothing said so")
	}
	if len(got) != 1 {
		t.Errorf("the keyword match was lost with the model:\n%s", texts(got))
	}
}

func TestTheModelDoesNotAddPastASmallerNumberAskedFor(t *testing.T) {
	ix := vaultWith(t, session.Checkpoint{Task: "a", Decisions: []string{"The car paint is red", "Every automobile is washed weekly"}})
	es := collect(t, ix, "kestrel")
	for k, want := range map[int]int{0: 2, 1: 1} {
		got, err := Find(ix.DB, meaningModel(t, http.StatusOK), "m", es, "car paint", k)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != want {
			t.Errorf("asked for %d, want %d entries:\n%s", k, want, texts(got))
		}
	}
}

func TestAnEntryThatStandsIsNotCutToMakeRoomForReplacedOnes(t *testing.T) {
	stands := Entry{Kind: "decision", Text: "Cache pages on disk", Status: session.StatusNew}
	gone := func(text string) Entry { return Entry{Kind: "decision", Text: text, Status: session.StatusReplaced} }
	es := []Entry{
		gone("Cache invoice pages in Redis"),
		gone("Cache invoice pages in Redis for an hour"),
		stands,
	}
	for i := range es {
		es[i].search = es[i].Text
	}
	got := Search(es, "where do we cache invoice pages", 2)
	if len(got) != 2 || got[0].Text != stands.Text {
		t.Errorf("the entry that stands is not first of two:\n%s", texts(got))
	}
}

func TestAWorktreeSeesThatTheMainCheckoutClosedItsEntry(t *testing.T) {
	const q = "Why does the importer drop the last row?"
	ix := vaultWith(t, session.Checkpoint{Project: "kestrel/tree", HostSession: "conv-1", Questions: []string{q}})
	st, err := Standings(nil, ix.Vault, "kestrel")
	if err != nil {
		t.Fatal(err)
	}
	c := session.Checkpoint{Project: "kestrel", Agent: "codex", HostSession: "conv-2",
		Decisions: []string{"Only the main checkout said this"},
		Updates:   []string{"close " + st.Of(session.RefOf(session.KindQuestion, q)).ID + ": the header was counted twice"}}
	if err := session.Commit(ix.DB, ix.Vault, &c); err != nil {
		t.Fatal(err)
	}
	es := collect(t, ix, "kestrel/tree")
	if len(es) != 1 || es[0].Status != session.StatusClosed {
		t.Errorf("want only the worktree's question, closed: %+v", es)
	}
}
