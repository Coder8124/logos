package rename

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Coder8124/logos/internal/index"
	"github.com/Coder8124/logos/internal/memory"
)

// storedVault is a real vault with two memories in "alpha" and one in
// "alpha-www", written the way every command writes them.
func storedVault(t *testing.T) (*index.Index, string) {
	t.Helper()
	v := t.TempDir()
	ix, err := index.Open(v)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	if err := memory.Init(ix.DB); err != nil {
		t.Fatal(err)
	}
	for _, m := range []memory.Memory{
		{Kind: memory.Fact, Project: "alpha", Text: "The cursor is base64"},
		{Kind: memory.Preference, Project: "alpha", Text: "Prefer table tests, set project=alpha"},
		{Kind: memory.Fact, Project: "alpha-www", Text: "The site is static"},
	} {
		if _, err := memory.Store(ix.DB, nil, "", &m); err != nil {
			t.Fatal(err)
		}
	}
	return ix, v
}

func projects(t *testing.T, ix *index.Index) map[string]string {
	t.Helper()
	all, err := memory.All(ix.DB)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, m := range all {
		got[m.Text] = m.Project
	}
	return got
}

func TestARenamedMemoryKeepsItsNewProjectAfterTheIndexIsRebuilt(t *testing.T) {
	ix, v := storedVault(t)
	res, err := Run(ix.DB, v, "alpha", "beta", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Memories != 2 {
		t.Errorf("counted %d memories, want 2: each is in its own file and the digest", res.Memories)
	}
	check := func(when string, ix *index.Index) {
		t.Helper()
		got := projects(t, ix)
		if got["The cursor is base64"] != "beta" || got["Prefer table tests, set project=alpha"] != "beta" {
			t.Errorf("%s the memories are filed under %v, want beta", when, got)
		}
		if got["The site is static"] != "alpha-www" {
			t.Errorf("%s alpha-www moved too: %v", when, got)
		}
	}
	if _, _, err := memory.Import(ix.DB, nil, "", v); err != nil {
		t.Fatal(err)
	}
	check("after an index", ix)

	ix.Close()
	if err := os.RemoveAll(filepath.Join(v, ".logos")); err != nil {
		t.Fatal(err)
	}
	fresh, err := index.Open(v)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if err := memory.Init(fresh.DB); err != nil {
		t.Fatal(err)
	}
	if _, _, err := memory.Import(fresh.DB, nil, "", v); err != nil {
		t.Fatal(err)
	}
	check("after deleting the index", fresh)
}

func TestAWriteAfterARenameIsNotRefusedAsAHandEdit(t *testing.T) {
	ix, v := storedVault(t)
	if _, err := Run(ix.DB, v, "alpha", "beta", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := memory.Store(ix.DB, nil, "", &memory.Memory{Kind: memory.Fact, Project: "beta", Text: "Retries use jitter"}); err != nil {
		t.Errorf("storing after a rename: %v", err)
	}
	all, err := memory.All(ix.DB)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if err := memory.Pin(ix.DB, m.ID); err != nil {
			t.Errorf("pinning %q after a rename: %v", m.Text, err)
		}
	}
}

// The guard the rename must not switch off: re-stamping a file somebody edited
// would let the next write replace their words.
func TestARenameLeavesAHandEditedMemoryFileProtected(t *testing.T) {
	ix, v := storedVault(t)
	files, _ := filepath.Glob(filepath.Join(v, "memories", "preference", "*.md"))
	if len(files) != 1 {
		t.Fatalf("want one preference file, got %v", files)
	}
	edited := strings.Replace(read(t, files[0]), "Prefer table tests", "Always use table tests", 1)
	if err := os.WriteFile(files[0], []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ix.DB, v, "alpha", "beta", false, false); err != nil {
		t.Fatal(err)
	}
	got := read(t, files[0])
	if !strings.Contains(got, "Always use table tests") || !strings.Contains(got, "project=beta") {
		t.Errorf("the edited file should keep its words and move project:\n%s", got)
	}
	all, err := memory.All(ix.DB)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.Kind == memory.Preference && memory.Pin(ix.DB, m.ID) == nil {
			t.Error("a write went over the hand edit without refusing")
		}
	}
	if got := read(t, files[0]); !strings.Contains(got, "Always use table tests") {
		t.Errorf("the hand edit was lost:\n%s", got)
	}
}

func TestADryRunCountsMemoryFilesAsTheRenameDoesAndWritesNone(t *testing.T) {
	ix, v := storedVault(t)
	snapshot := func() string {
		var b strings.Builder
		filepath.WalkDir(filepath.Join(v, "memories"), func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				b.WriteString(p + "\n" + read(t, p))
			}
			return nil
		})
		return b.String()
	}
	before := snapshot()
	dry, err := Run(ix.DB, v, "alpha", "beta", true, false)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot() != before {
		t.Error("the dry run changed a memory file")
	}
	wet, err := Run(ix.DB, v, "alpha", "beta", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if dry.Memories != wet.Memories || dry.Memories != 2 {
		t.Errorf("dry run counted %d memories, the rename %d, want 2 and 2", dry.Memories, wet.Memories)
	}
}
