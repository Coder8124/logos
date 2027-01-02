package session

import (
	"reflect"
	"testing"
)

func TestAnItemCutInTwoAtASemicolonIsReadAsOneDecision(t *testing.T) {
	c := Checkpoint{Decisions: []string{"<item>Never tune on the set", "use practice tasks instead</item>", "Keep SQLite", "<item>Ship it</item>"}}
	if n := c.Repair(); n != 3 {
		t.Errorf("Repair counted %d lines, want 3", n)
	}
	want := []string{"Never tune on the set; use practice tasks instead", "Keep SQLite", "Ship it"}
	if !reflect.DeepEqual(c.Decisions, want) {
		t.Errorf("got %q, want %q", c.Decisions, want)
	}
}

func TestAListThatRanIntoAnotherGoesBackToItsOwnField(t *testing.T) {
	c := Checkpoint{
		Decisions: []string{"Use one queue", "worktree removed.</decisions>", `<parameter name="failed">Not measured here`, "gate-only change</failed>"},
		Failed:    []string{"Redis store"},
	}
	c.Repair()
	if want := []string{"Use one queue", "worktree removed."}; !reflect.DeepEqual(c.Decisions, want) {
		t.Errorf("decisions = %q, want %q", c.Decisions, want)
	}
	if want := []string{"Redis store", "Not measured here", "gate-only change"}; !reflect.DeepEqual(c.Failed, want) {
		t.Errorf("failed = %q, want %q", c.Failed, want)
	}
}

func TestLinesThatWriteAboutTagsAreLeftAlone(t *testing.T) {
	lines := []string{
		"#341: the host wraps it in `<environment_context>`",
		"timeout 15 `<cmd>` hangs",
		`Strip <parameter name="failed"> before saving, because it leaks`,
		"The list ended in </item>",
		`<parameter name="whatever">kept, because no list has that name`,
		"Close the block with </details>",
	}
	c := Checkpoint{Decisions: append([]string(nil), lines...)}
	if n := c.Repair(); n != 0 || !reflect.DeepEqual(c.Decisions, lines) {
		t.Errorf("changed %d lines: %q", n, c.Decisions)
	}
}

func TestAnItemNothingClosesDoesNotSwallowTheDecisionsAfterIt(t *testing.T) {
	c := Checkpoint{Decisions: []string{"<item>First", "Second", "Third"}}
	c.Repair()
	if want := []string{"First", "Second", "Third"}; !reflect.DeepEqual(c.Decisions, want) {
		t.Errorf("got %q, want %q", c.Decisions, want)
	}
}

func TestARepairedVerifiedLineKeepsItsUnseenMark(t *testing.T) {
	c := Checkpoint{Verified: []string{"<item>go test passed", "50 packages</item>", "lint ok"}, Unseen: []string{"<item>go test passed"}}
	c.Repair()
	if want := []string{"go test passed; 50 packages"}; !reflect.DeepEqual(c.Unseen, want) {
		t.Errorf("unseen = %q, want %q", c.Unseen, want)
	}
}

// An auto record is parsed, changed and written back, so ParseCheckpoint must
// not repair or old files would be edited by a reader.
func TestOnlyReadCheckpointRepairs(t *testing.T) {
	c := Checkpoint{Project: "shop", Agent: "a", Task: "t", Decisions: []string{"<item>Ship it</item>"}}
	raw := c.Markdown("20261226-120000-a")
	if got := ParseCheckpoint(raw); got.Decisions[0] != "<item>Ship it</item>" || got.Repaired != 0 {
		t.Errorf("ParseCheckpoint repaired: %q", got.Decisions)
	}
	if got := ReadCheckpoint(raw); got.Decisions[0] != "Ship it" || got.Repaired != 1 {
		t.Errorf("ReadCheckpoint = %q, repaired %d", got.Decisions, got.Repaired)
	}
}

func TestAnEntrySayingNothingWasRuledOutIsNotADeadEnd(t *testing.T) {
	for _, s := range []string{"none", "Nothing ruled out; no code changed", "Nothing was ruled out this session. Docs only.", "No approach abandoned: it worked", "None this session. Straight fix."} {
		if IsDeadEnd(s) {
			t.Errorf("%q counted as a dead end", s)
		}
	}
	for _, s := range []string{
		"Redis store: unreachable", "Nothing ruled out, the cache was slow", "Nothing ruled out except the cache",
		"Nothing ruled out; route: poll the API | observation: rate limited", "Nothing ruled out. Tried polling but it was rate limited",
		"None: the driver returns None", "None of the retries worked. Gave up",
	} {
		if !IsDeadEnd(s) {
			t.Errorf("%q lost as a dead end", s)
		}
	}
}
