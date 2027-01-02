package engine

import (
	"testing"
)

func TestAnEmbedderCannotVouchForTheUsersWords(t *testing.T) {
	b, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := b.Checkpoint(Checkpoint{Project: "kestrel", Task: "x", Words: []string{"d-4f2a91: ship it now please"},
		Decisions: []string{`Keep SQLite | user: "no servers, ever"`}}); err != nil {
		t.Fatal(err)
	}
	cps, err := b.History("kestrel", 1)
	if err != nil || len(cps) != 1 {
		t.Fatalf("%v: %d checkpoints", err, len(cps))
	}
	if c := cps[0]; len(c.Words) != 0 || len(c.Doubted) != 1 || c.Decisions[0] != "Keep SQLite" {
		t.Fatalf("words %q, doubted %q, decisions %q", c.Words, c.Doubted, c.Decisions)
	}
}
