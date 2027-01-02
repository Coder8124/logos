package ingest

import (
	"errors"
	"strings"
	"testing"

	"github.com/Coder8124/logos/internal/exclude"
	"github.com/Coder8124/logos/internal/session"
	"github.com/Coder8124/logos/internal/transcript"
)

// conversation makes turns the live transcript of every session.
func conversation(t *testing.T, err error, turns ...transcript.Turn) {
	t.Helper()
	was := findTranscript
	findTranscript = func(_, _, _ string) (*transcript.Session, error) {
		return &transcript.Session{Turns: turns}, err
	}
	t.Cleanup(func() { findTranscript = was })
}

func user(s string) transcript.Turn { return transcript.Turn{Role: "user", Text: s} }

func checked(t *testing.T, decision string) *session.Checkpoint {
	t.Helper()
	c := &session.Checkpoint{HostSession: "abc", Decisions: []string{decision}}
	CheckWords(t.TempDir(), c, "claude-code")
	if strings.Contains(c.Decisions[0], "user:") {
		t.Errorf("the quote is still part of the entry: %q", c.Decisions[0])
	}
	return c
}

func TestAQuoteTheUserTypedIsKeptWithItsEntry(t *testing.T) {
	conversation(t, nil, user("hi there"), user("ok so\nno servers, ever.  And don’t use Redis for this"),
		user("use Postgres for this? no way"), user("please don't\nadd a queue here"))
	for quote, want := range map[string]string{
		"no servers, ever.":             "…no servers, ever.",
		"no servers, ever":              "…no servers, ever",
		"don't use Redis for this":      "…don't use Redis for this",
		"use Redis for this":            "…use Redis for this",
		"don't use Redis":               "…don't use Redis…",
		"no servers,   ever. And don't": "…no servers, ever. And don't…",
		"ok so no servers, ever.":       "ok so no servers, ever.",
		"use Postgres for this":         "use Postgres for this?",
		"add a queue here":              "…add a queue here",
		"… use Redis for this":          "…use Redis for this",
	} {
		c := checked(t, `Keep SQLite, because it ships | user: "`+quote+`"`)
		if len(c.Doubted) != 0 || len(c.Words) != 1 || !strings.HasSuffix(c.Words[0], ": "+want) {
			t.Errorf("%q: words %q, doubted %q; want %q", quote, c.Words, c.Doubted, want)
		}
	}
}

func TestAQuoteTheUserDidNotTypeIsNeverKeptAsTheirs(t *testing.T) {
	conversation(t, nil,
		user("please use Google login everywhere. yes"),
		user("I think we can't use Redis, only non-blocking calls"),
		transcript.Turn{Role: "assistant", Text: "I would drop the billing table"},
		transcript.Turn{Role: "host", Text: "always run the formatter first"},
		transcript.Turn{Role: "tool", Text: "never push to main directly"})
	for quote, why := range map[string]string{
		"drop the billing table":         "not found",
		"always run the formatter first": "not found",
		"never push to main directly":    "not found",
		"please use Goo":                 "not found", // half a word
		"I think we can":                 "not found", // half of "can't"
		"blocking calls":                 "not found", // half of "non-blocking"
		"Please use Google login":        "not found", // changed
		"please use login everywhere":    "not found", // a word dropped
		"yes":                            "too short",
	} {
		c := checked(t, `Keep SQLite | user: "`+quote+`"`)
		if len(c.Words) != 0 || len(c.Doubted) != 1 || !strings.Contains(c.Doubted[0], why) || !strings.Contains(c.Doubted[0], quote) {
			t.Errorf("%q: words %q, doubted %q; want it doubted as %q", quote, c.Words, c.Doubted, why)
		}
	}
}

func TestAQuoteThatCouldNotBeCheckedSaysWhy(t *testing.T) {
	for name, tc := range map[string]struct {
		err           error
		host, harness string
		want          string
	}{
		"no conversation": {nil, "", "claude-code", "did not say which conversation"},
		"no harness":      {nil, "abc", "", "not named"},
		"no file":         {errors.New("no transcript here"), "abc", "claude-code", "no transcript here"},
		"excluded":        {&exclude.Skipped{Reason: "private"}, "abc", "claude-code", "private"},
	} {
		conversation(t, tc.err, user("no servers, ever"))
		c := &session.Checkpoint{HostSession: tc.host, Decisions: []string{`Keep SQLite | user: "no servers, ever"`}}
		CheckWords(t.TempDir(), c, tc.harness)
		if len(c.Words) != 0 || len(c.Doubted) != 1 || !strings.Contains(c.Doubted[0], "not checked: ") || !strings.Contains(c.Doubted[0], tc.want) ||
			// It may be something the user marked private: nobody could look.
			strings.Contains(c.Doubted[0], "no servers") || !strings.Contains(c.Doubted[0], "left out") {
			t.Errorf("%s: words %q, doubted %q", name, c.Words, c.Doubted)
		}
	}
}

// Neither list can be handed in: a checkpoint read from somebody's JSON would
// otherwise arrive with its quotes already confirmed.
func TestWordsAlreadyOnACheckpointAreNotTrusted(t *testing.T) {
	conversation(t, nil, user("no servers, ever"))
	c := &session.Checkpoint{HostSession: "abc", Words: []string{"d-000000: ship it now please"}}
	CheckWords(t.TempDir(), c, "claude-code")
	if len(c.Words) != 0 {
		t.Fatalf("kept %q", c.Words)
	}
}

func TestATokenInAQuoteIsMaskedAndCounted(t *testing.T) {
	token := "ghp_" + strings.Repeat("aB3dE6gH9", 4)
	conversation(t, nil, user("deploy with "+token+" from now on"))
	c := checked(t, `Deploy with the bot account | user: "deploy with `+token+` from now on"`)
	if all := strings.Join(append(c.Words, c.Doubted...), "\n"); strings.Contains(all, token) || len(c.Words) != 1 {
		t.Fatalf("words %q, doubted %q", c.Words, c.Doubted)
	}
	if len(c.Redactions) == 0 {
		t.Fatal("masked without being counted")
	}
}

func TestAQuoteInAScriptWithoutSpacesIsFound(t *testing.T) {
	conversation(t, nil, user("数据库不要使用服务器，永远不要"))
	if c := checked(t, `Keep SQLite | user: "不要使用服务器"`); len(c.Words) != 1 || !strings.Contains(c.Words[0], "…不要使用服务器…") {
		t.Fatalf("words %q, doubted %q", c.Words, c.Doubted)
	}
}

func TestAQuoteThatMayBePrivateIsNotWrittenDown(t *testing.T) {
	const quote = "the client Acme is leaving in March"
	for name, err := range map[string]error{"a private span": nil, "an excluded session": &exclude.Skipped{Reason: "private"}} {
		conversation(t, err, user("<private>"+quote+"</private> so drop the export"))
		c := checked(t, `Drop the export | user: "`+quote+`"`)
		if len(c.Words) != 0 || len(c.Doubted) != 1 || strings.Contains(c.Doubted[0], "Acme") || !strings.Contains(c.Doubted[0], "left out") {
			t.Errorf("%s: words %q, doubted %q", name, c.Words, c.Doubted)
		}
	}
}

func TestAQuoteOnAVerifiedLineIsCheckedAndNeverLeftAsIfItWere(t *testing.T) {
	conversation(t, nil, user("no servers, ever"))
	c := &session.Checkpoint{HostSession: "abc", Verified: []string{`The binary starts offline | user: "ship it on Friday"`, "go test ./... passes"}}
	CheckWords(t.TempDir(), c, "claude-code")
	if c.Verified[0] != "The binary starts offline" || c.Verified[1] != "go test ./... passes" {
		t.Errorf("left %q", c.Verified)
	}
	if len(c.Words) != 0 || len(c.Doubted) != 1 || !strings.Contains(c.Doubted[0], "no ID") {
		t.Errorf("words %q, doubted %q", c.Words, c.Doubted)
	}
}

func TestAQuoteCutAfterAnAbbreviationShowsTheCut(t *testing.T) {
	conversation(t, nil, user("never add a server, e.g. use Redis for the cache"),
		user("do not pick anything hosted, i.e. Postgres on a box"),
		user("I am not sure... drop the billing table"),
		user("Plan 9 vs. the small binary we ship"),
		user("1. keep the command line tool. Then write docs"))
	for quote, want := range map[string]string{
		"use Redis for the cache":     "…use Redis for the cache",
		"never add a server, e.g.":    "never add a server, e.g.…",
		"Postgres on a box":           "…Postgres on a box",
		"drop the billing table":      "…drop the billing table",
		"the small binary we ship":    "…the small binary we ship",
		"keep the command line tool.": "keep the command line tool.",
	} {
		c := checked(t, `Keep SQLite | user: "`+quote+`"`)
		if len(c.Words) != 1 || !strings.HasSuffix(c.Words[0], ": "+want) {
			t.Errorf("%q: words %q, doubted %q; want %q", quote, c.Words, c.Doubted, want)
		}
	}
}
