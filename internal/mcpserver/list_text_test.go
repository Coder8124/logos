package mcpserver

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Coder8124/logos/internal/session"
)

func TestAListSentAsTextKeepsEachItemWhole(t *testing.T) {
	for _, c := range []struct {
		name, key, in string
		want          []string
	}{
		{"prose keeps its semicolons", "decisions", "Keep SQLite; Postgres needs a server", []string{"Keep SQLite; Postgres needs a server"}},
		{"a line each", "decisions", "one\ntwo", []string{"one", "two"}},
		{"tagged items", "decisions", "<item>a; b\n c</item><item>d</item>", []string{"a; b c", "d"}},
		{"a JSON array", "decisions", `["a; b", "c"]`, []string{"a; b", "c"}},
		{"wrapped bullets", "decisions", "- a long\n  line\n- b", []string{"a long line", "b"}},
		{"a bullet wrapped without indentation", "decisions", "- a long\nline\n- b", []string{"a long line", "b"}},
		{"a bullet wrapped before a name", "decisions", "- Keep SQLite, because\nPostgres needs a server", []string{"Keep SQLite, because Postgres needs a server"}},
		{"a bullet wrapped before a path", "decisions", "- The fix lives in the file\n`internal/x.go`\n- Keep SQLite", []string{"The fix lives in the file `internal/x.go`", "Keep SQLite"}},
		{"a bullet wrapped before a number", "decisions", "- The upload limit is now\n5 MB", []string{"The upload limit is now 5 MB"}},
		{"a bullet wrapped after into", "decisions", "- Do not move this into\nPostgres", []string{"Do not move this into Postgres"}},
		{"a finished bullet before a path", "decisions", "- Use SQLite.\n`logos init` stays", []string{"Use SQLite.", "`logos init` stays"}},
		{"an unmarked item in a script with no capitals", "decisions", "- Use SQLite\n保留命令行", []string{"Use SQLite", "保留命令行"}},
		{"an item whose bullet was left off", "decisions", "- Use SQLite\nKeep the CLI", []string{"Use SQLite", "Keep the CLI"}},
		{"the same in an indented list", "decisions", "\n  - Use SQLite\n  Keep the CLI\n  - b\n    Wrapped", []string{"Use SQLite", "Keep the CLI", "b Wrapped"}},
		{"a flag is not a bullet", "commands", "--no-verify was used", []string{"--no-verify was used"}},
		{"paths after a bullet", "files", "- internal/x.go\n.github/workflows/ci.yml\ncmd/main.go", []string{"internal/x.go", ".github/workflows/ci.yml", "cmd/main.go"}},
		{"commands after a bullet", "commands", "- go vet ./cmd\n./scripts/check.sh\ngo test ./...", []string{"go vet ./cmd", "./scripts/check.sh", "go test ./..."}},
		{"a command that wraps", "commands", "- docker run --rm \\\nmyimage go test ./...\n- go vet ./... &&\ngo test ./...\ngofmt -l .", []string{"docker run --rm myimage go test ./...", "go vet ./... && go test ./...", "gofmt -l ."}},
		{"an indented command", "commands", "- go test\n  ./cmd", []string{"go test ./cmd"}},
		{"files are still cut", "files", "a.go; b.go\nc.go", []string{"a.go", "b.go", "c.go"}},
		{"two records on a line", "failed", "route: x | observation: y; route: z | observation: w", []string{"route: x | observation: y", "route: z | observation: w"}},
		{"two updates on a line", "updates", "close q-81c0de: done; it held; confirm d-4f2a91", []string{"close q-81c0de: done; it held", "confirm d-4f2a91"}},
		{"numbered updates on a line", "updates", "1. confirm d-4f2a91; 2. close q-81c0de", []string{"1. confirm d-4f2a91", "2. close q-81c0de"}},
		{"a suggestion after an update", "updates", "confirm d-4f2a91; suggest close q-81c0de: answered", []string{"confirm d-4f2a91", "suggest close q-81c0de: answered"}},
		{"nothing", "failed", " \n", nil},
	} {
		if got := argList(map[string]any{c.key: c.in}, c.key); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// The receipt says a line was cleaned, so the agent can check the lists still
// read as it meant them.
func TestACheckpointCleansLeakedTagsBeforeSavingAndSaysSo(t *testing.T) {
	c, vault := startNoModel(t)
	line, ok := call(t, c, 3, "checkpoint", map[string]any{
		"project":   "kestrel",
		"decisions": []string{"<item>Use one queue", "it is simpler</item>"},
		"next":      "carry on",
	})
	if !ok || !strings.Contains(line, "Cleaned 2 list lines") {
		t.Errorf("the receipt does not say what was cleaned:\n%s", truncateForLog(line))
	}
	hist, err := session.History(vault, "kestrel", 1)
	if err != nil || len(hist) != 1 {
		t.Fatalf("history: %d checkpoints, %v", len(hist), err)
	}
	if hist[0].Repaired != 0 || !reflect.DeepEqual(hist[0].Decisions, []string{"Use one queue; it is simpler"}) {
		t.Errorf("the file was saved with the tags in it: %q", hist[0].Decisions)
	}
}
