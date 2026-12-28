package session

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/Coder8124/logos/internal/gitstate"
	"github.com/Coder8124/logos/internal/text"
	"github.com/Coder8124/logos/internal/untrusted"
)

// The checkpoint's on-disk form.
//
// It is a plain vault note — the same frontmatter dialect internal/vault
// already parses — which is the whole reason for choosing markdown over a
// table. Because it is a note, `logos index` embeds it, the graph links it to
// its project through the checkpoint_of relation, and "where did we leave off?"
// becomes an ordinary retrieval question that needed no retrieval code. A row
// in SQLite would have bought none of that.
//
// Markdown and ParseCheckpoint are inverses, and the round trip is tested. That
// property is what lets Latest read the vault directly and lets a checkpoint
// survive a rebuilt index.

// Markdown renders the checkpoint as a vault note. follows is the session id of
// the previous checkpoint, linking the chain backwards; empty for the first.
func (c Checkpoint) Markdown(follows string) string {
	var b strings.Builder

	b.WriteString("---\n")
	b.WriteString("type: checkpoint\n")
	fmt.Fprintf(&b, "title: %s\n", yamlStr(c.title()))
	fmt.Fprintf(&b, "project: %s\n", yamlStr(c.Project))
	fmt.Fprintf(&b, "agent: %s\n", yamlStr(c.Agent))
	fmt.Fprintf(&b, "session: %s\n", yamlStr(c.Session))
	if c.HostSession != "" {
		fmt.Fprintf(&b, "host_session: %s\n", yamlStr(c.HostSession))
	}
	if c.HandoffTo != "" {
		fmt.Fprintf(&b, "handoff_to: %s\n", yamlStr(c.HandoffTo))
	}
	if c.AutoClosed {
		b.WriteString("auto_closed: true\n")
	}
	if c.Auto {
		b.WriteString("auto: true\n")
	}
	if c.Turns > 0 {
		fmt.Fprintf(&b, "transcript_turns: %d\n", c.Turns)
		if h := strings.TrimSpace(c.Harness); h != "" {
			fmt.Fprintf(&b, "transcript_harness: %s\n", yamlStr(h))
		}
	}
	if in := c.Inferred; in != nil {
		fmt.Fprintf(&b, "inferred_by: %s\n", yamlStr(in.By))
		fmt.Fprintf(&b, "inferred_at: %s\n", rfc3339(in.At))
		if in.Turns > 0 {
			fmt.Fprintf(&b, "inferred_turns: %d\n", in.Turns)
		}
	}
	// The observed half. In frontmatter rather than a prose section because it
	// is structured, machine-written, and the thing a later query will filter on
	// — "what was the tree at, when this was decided" is a lookup, not reading.
	if !c.Git.Empty() {
		if c.Git.Branch != "" {
			fmt.Fprintf(&b, "branch: %s\n", yamlStr(c.Git.Branch))
		}
		if c.Git.Commit != "" {
			fmt.Fprintf(&b, "commit: %s\n", yamlStr(c.Git.Commit))
		}
		if c.Git.Subject != "" {
			fmt.Fprintf(&b, "commit_subject: %s\n", yamlStr(c.Git.Subject))
		}
		if c.Git.Dirty > 0 {
			fmt.Fprintf(&b, "uncommitted: %d\n", c.Git.Dirty)
		}
		// Kept so a rebuilt index does not turn "could not read" back into
		// "clean", which is what the missing uncommitted line would say (#204).
		if c.Git.Unreadable {
			b.WriteString("uncommitted_unreadable: true\n")
		}
		if c.Git.Worktree != "" {
			fmt.Fprintf(&b, "worktree: %s\n", yamlStr(c.Git.Worktree))
		}
		if c.Git.Remote != "" {
			fmt.Fprintf(&b, "remote: %s\n", yamlStr(c.Git.Remote))
		}
		if c.Git.Root != "" {
			fmt.Fprintf(&b, "repo_root: %s\n", yamlStr(c.Git.Root))
		}
		// The paths git observed as changed. Collected since gitstate existed and
		// then dropped on the floor here, which quietly cost `logos why` its best
		// input: that command joins a path against what a checkpoint touched, and
		// the only list it could see was the agent's own `files` — optional over
		// MCP and not settable from the CLI at all. So the feature reported "no
		// checkpoint mentions this file" about files named in the checkpoint
		// sitting right in front of it.
		//
		// Separate from `## Files` on purpose. That section is what the agent
		// says it worked on; this is what the repository says changed. When they
		// disagree the difference is worth being able to see.
		if len(c.Git.Files) > 0 {
			b.WriteString("touched:\n")
			for _, f := range c.Git.Files {
				fmt.Fprintf(&b, "  - %s\n", yamlStr(f))
			}
		}
	}
	b.WriteString("relations:\n")
	fmt.Fprintf(&b, "  - { pred: checkpoint_of, obj: %s, conf: 1.0, src: stated }\n", linkStr(c.Project))
	if follows != "" {
		fmt.Fprintf(&b, "  - { pred: follows, obj: %s, conf: 1.0, src: stated }\n", linkStr(follows))
	}
	// first_seen is what the indexer and the graph's time scrubber read, and it
	// is day-resolution. checkpointed carries the real instant, because "how
	// long ago did the last agent stop" is a question an agent will reason about
	// and rounding it to a date turns seconds into hours.
	fmt.Fprintf(&b, "first_seen: %s\n", time.Unix(c.TS, 0).Format("2006-01-02"))
	fmt.Fprintf(&b, "checkpointed: %s\n", rfc3339(c.TS))
	b.WriteString("---\n")

	section(&b, secTask, c.Task)
	section(&b, secIntent, c.Intent)
	section(&b, secState, c.State)
	bullets(&b, secDecisions, c.Decisions)
	bullets(&b, secFailed, c.Failed)
	bullets(&b, secVerified, c.Verified)
	bullets(&b, secUnseen, c.Unseen)
	bullets(&b, secBlockers, c.Blockers)
	bullets(&b, secUpdates, c.Updates)
	bullets(&b, secWords, c.Words)
	bullets(&b, secDoubted, c.Doubted)
	bullets(&b, secCommands, c.Commands)
	bullets(&b, secQuestions, c.Questions)
	bullets(&b, secFiles, c.Files)
	section(&b, secNext, c.Next)
	if in := c.Inferred; in != nil {
		bullets(&b, secInferredWanted, in.Wanted)
		bullets(&b, secInferredVerified, in.Verified)
		bullets(&b, secInferredFailed, in.Failed)
		bullets(&b, secInferredDecided, in.Decided)
	}

	return b.String()
}

// Section headings. Parsing keys off these exact strings, so they are constants
// rather than literals scattered across the renderer.
const (
	secTask      = "Task"
	secIntent    = "Intent"
	secState     = "State"
	secDecisions = "Decisions"
	secFailed    = "Didn't work"
	secVerified  = "Verified"
	secUnseen    = "Verified, but not in the activity log"
	secBlockers  = "Blockers"
	secUpdates   = "Updates"
	secWords     = "The user's words"
	secDoubted   = "Quoted as the user's, but not confirmed"
	secCommands  = "Commands run"
	secQuestions = "Open questions"
	secFiles     = "Files"
	secNext      = "Next"
	// Headings of their own, not a flag on the ones above: anything that reads
	// "Didn't work" off a checkpoint — before_you_try, a resume's list of what
	// was ruled out — must not find a reading of a transcript there.
	secInferredVerified = "Inferred from the transcript: verified"
	secInferredFailed   = "Inferred from the transcript: didn't work"
	secInferredDecided  = "Inferred from the transcript: decided"
	secInferredWanted   = "Inferred from the transcript: what they wanted"
)

func (c Checkpoint) title() string {
	t := oneLine(c.Task)
	if t == "" {
		t = oneLine(c.Next)
	}
	if t == "" {
		t = "checkpoint"
	}
	if utf8.RuneCountInString(t) > 70 {
		// By characters: this title is written into the vault, and a byte cut
		// put invalid UTF-8 there for any task in a non-Latin script (#177).
		t = strings.TrimSpace(text.Truncate(t, 70)) + "…"
	}
	return c.Project + " — " + t
}

func section(b *strings.Builder, heading, body string) {
	body = strings.TrimSpace(body)
	if body == "" {
		return
	}
	fmt.Fprintf(b, "\n## %s\n\n%s\n", heading, escapeHeadings(body))
}

// escapeHeadings and unescapeHeadings keep a field's own text out of the note's
// structure. The sections that delimit a checkpoint are "## " lines, and every
// field is free text an agent wrote — so an unescaped body *was* the structure.
// Both directions were reachable: a "## Task" inside `next` forged the field the
// resuming agent reads first, and a heading inside `task` ended its own section,
// blanking the real task and reporting success. A backslash is markdown's own
// escape, so the file still reads correctly to a human and the round trip stays
// exact.
func escapeHeadings(body string) string {
	lines := strings.Split(body, "\n")
	for i, l := range lines {
		indent := len(l) - len(strings.TrimLeft(l, " \t"))
		rest := l[indent:]
		// One more backslash than the line already has, so an escaped line and a
		// line that literally begins "\## " stay distinguishable.
		if n := len(rest) - len(strings.TrimLeft(rest, "\\")); strings.HasPrefix(rest[n:], "#") {
			lines[i] = l[:indent] + "\\" + rest
		}
	}
	return strings.Join(lines, "\n")
}

func unescapeHeadings(body string) string {
	lines := strings.Split(body, "\n")
	for i, l := range lines {
		indent := len(l) - len(strings.TrimLeft(l, " \t"))
		rest := l[indent:]
		n := len(rest) - len(strings.TrimLeft(rest, "\\"))
		if n > 0 && strings.HasPrefix(rest[n:], "#") {
			lines[i] = l[:indent] + rest[1:]
		}
	}
	return strings.Join(lines, "\n")
}

func bullets(b *strings.Builder, heading string, items []string) {
	items = nonEmpty(items)
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "\n## %s\n\n", heading)
	for _, it := range items {
		// One bullet is one line. parseBullets only ever read the first line of a
		// multi-line item, so every line after it was written to the vault and
		// then silently lost on the way back — and any of those lines could be a
		// "## " heading. Collapsing here makes the list written and the list read
		// back the same list.
		fmt.Fprintf(b, "- %s\n", untrusted.Inline(it))
	}
}

type checkpointFM struct {
	Project       string `yaml:"project"`
	Agent         string `yaml:"agent"`
	Session       string `yaml:"session"`
	HostSession   string `yaml:"host_session"`
	HandoffTo     string `yaml:"handoff_to"`
	AutoClosed    bool   `yaml:"auto_closed"`
	Auto          bool   `yaml:"auto"`
	InferredBy    string `yaml:"inferred_by"`
	InferredAt    string `yaml:"inferred_at"`
	InferredTurns int    `yaml:"inferred_turns"`
	Turns         int    `yaml:"transcript_turns"`
	Harness       string `yaml:"transcript_harness"`
	FirstSeen     string `yaml:"first_seen"`
	Checkpointed  string `yaml:"checkpointed"`
	// The observed half, round-tripped so a rebuilt index and a hand-read file
	// agree with each other.
	Branch        string   `yaml:"branch"`
	Commit        string   `yaml:"commit"`
	CommitSubject string   `yaml:"commit_subject"`
	Uncommitted   int      `yaml:"uncommitted"`
	Unreadable    bool     `yaml:"uncommitted_unreadable"`
	Worktree      string   `yaml:"worktree"`
	Remote        string   `yaml:"remote"`
	RepoRoot      string   `yaml:"repo_root"`
	Touched       []string `yaml:"touched"`
}

// ParseCheckpoint reads a checkpoint back from its note. It is forgiving in the
// same way internal/vault is: a note that has been hand-edited into a shape we
// did not write should still yield whatever is recognisable, because the
// alternative is silently losing the record.
func ParseCheckpoint(raw string) Checkpoint {
	fmStr, body := splitFM(raw)

	var fm checkpointFM
	if fmStr != "" {
		_ = yaml.Unmarshal([]byte(fmStr), &fm)
	}
	c := Checkpoint{
		Project:     fm.Project,
		Agent:       fm.Agent,
		Session:     fm.Session,
		HostSession: fm.HostSession,
		HandoffTo:   fm.HandoffTo,
		AutoClosed:  fm.AutoClosed,
		Auto:        fm.Auto,
		Turns:       fm.Turns,
		Harness:     fm.Harness,
		Git: gitstate.State{
			Branch:     fm.Branch,
			Commit:     fm.Commit,
			Subject:    fm.CommitSubject,
			Dirty:      fm.Uncommitted,
			Unreadable: fm.Unreadable,
			Worktree:   fm.Worktree,
			Remote:     fm.Remote,
			Root:       fm.RepoRoot,
			Files:      fm.Touched,
		},
	}
	// Prefer the precise instant; fall back to the date for checkpoints written
	// before that field existed, or hand-edited ones.
	if t, err := time.Parse(time.RFC3339, fm.Checkpointed); err == nil {
		c.TS = t.Unix()
	} else if t, err := time.Parse("2006-01-02", fm.FirstSeen); err == nil {
		c.TS = t.Unix()
	}

	for heading, text := range sections(body) {
		switch heading {
		case secTask:
			c.Task = unescapeHeadings(text)
		case secIntent:
			c.Intent = unescapeHeadings(text)
		case secState:
			c.State = unescapeHeadings(text)
		case secNext:
			c.Next = unescapeHeadings(text)
		case secDecisions:
			c.Decisions = parseBullets(text)
		case secFailed:
			c.Failed = parseBullets(text)
		// Absent from every checkpoint written before these existed, which is
		// exactly what the switch already handles: an unrecognised heading is
		// skipped and a missing one leaves its field nil.
		case secVerified:
			c.Verified = parseBullets(text)
		case secUnseen:
			c.Unseen = parseBullets(text)
		case secBlockers:
			c.Blockers = parseBullets(text)
		case secUpdates:
			c.Updates = parseBullets(text)
		case secWords:
			c.Words = parseBullets(text)
		case secDoubted:
			c.Doubted = parseBullets(text)
		case secCommands:
			c.Commands = parseBullets(text)
		case secQuestions:
			c.Questions = parseBullets(text)
		case secFiles:
			c.Files = parseBullets(text)
		case secInferredVerified:
			inferred(&c, fm).Verified = parseBullets(text)
		case secInferredFailed:
			inferred(&c, fm).Failed = parseBullets(text)
		case secInferredDecided:
			inferred(&c, fm).Decided = parseBullets(text)
		case secInferredWanted:
			inferred(&c, fm).Wanted = parseBullets(text)
		}
	}
	// A distillation that kept nothing is still one that happened: without
	// this, resume would offer the same distillation again after every read.
	if c.Inferred == nil && (fm.InferredBy != "" || fm.InferredAt != "") {
		inferred(&c, fm)
	}
	return c
}

func inferred(c *Checkpoint, fm checkpointFM) *Inference {
	if c.Inferred == nil {
		c.Inferred = &Inference{By: fm.InferredBy, Turns: fm.InferredTurns}
		if t, err := time.Parse(time.RFC3339, fm.InferredAt); err == nil {
			c.Inferred.At = t.Unix()
		}
	}
	return c.Inferred
}

// sections splits a body into "## Heading" → text. Content before the first
// heading is discarded: it is not a section, and guessing which one it belongs
// to would be worse than dropping it.
func sections(body string) map[string]string {
	out := map[string]string{}
	var heading string
	var buf []string

	flush := func() {
		if heading != "" {
			out[heading] = strings.TrimSpace(strings.Join(buf, "\n"))
		}
		buf = buf[:0]
	}
	for _, line := range strings.Split(body, "\n") {
		if h, ok := strings.CutPrefix(line, "## "); ok {
			flush()
			heading = strings.TrimSpace(h)
			continue
		}
		buf = append(buf, line)
	}
	flush()
	return out
}

func parseBullets(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		for _, marker := range []string{"- ", "* ", "+ "} {
			if rest, ok := strings.CutPrefix(line, marker); ok {
				out = append(out, strings.TrimSpace(rest))
				break
			}
		}
	}
	return out
}

// splitFM peels a leading --- fenced block. Mirrors internal/vault's splitter;
// kept local because the checkpoint has its own frontmatter shape.
//
// A Windows editor's save — CRLF, a byte-order mark — is the same file, and is
// normalised here, where every parser of a session note passes. Left in,
// either one hid the frontmatter fence, and the note read back with its body
// but no project, session or time: not Empty, so nothing skipped it, just
// quietly wrong. Done in ParseCheckpoint alone, it left ParsePlan still
// reading a Windows-saved plan as one with no project. The whole file is
// normalised, not only the frontmatter, so a body line does not carry a stray
// \r into a field.
func splitFM(raw string) (string, string) {
	raw = strings.ReplaceAll(strings.TrimPrefix(raw, "\ufeff"), "\r\n", "\n")
	if !strings.HasPrefix(raw, "---\n") {
		return "", raw
	}
	rest := raw[4:]
	i := strings.Index(rest, "\n---\n")
	if i < 0 {
		return "", raw
	}
	return rest[:i], strings.TrimLeft(rest[i+5:], "\n")
}

// yamlStr quotes a scalar so a colon or a leading bracket in a task description
// cannot turn the frontmatter into something else.
func yamlStr(s string) string {
	b, err := yaml.Marshal(s)
	if err != nil {
		return `""`
	}
	return strings.TrimRight(string(b), "\n")
}

// rfc3339 is the instant in local time, unless the local offset is not a whole
// minute — a zone's local mean time before standard time, Los Angeles's
// -07:52:58 — which RFC3339 cannot write. Formatted anyway it rounded the
// offset and moved the instant by up to a minute on every rewrite. UTC holds
// the instant exactly, and only a hand-typed date before 1900 ever needs it.
func rfc3339(ts int64) string {
	t := time.Unix(ts, 0)
	if _, off := t.Zone(); off%60 != 0 {
		t = t.UTC()
	}
	return t.Format(time.RFC3339)
}

// linkStr is a "[[target]]" wikilink as a double-quoted YAML scalar. Written
// bare inside the quotes, a quote or backslash in the target — a hand-edited
// project, rendered again by InferAuto or GrowAuto — ended the string or began
// an escape, and yaml.v3 then refused the whole frontmatter. JSON's escaping is
// a subset of YAML's double-quoted form and leaves an ordinary name exactly as
// it was always written, which followsLink and every existing file rely on.
//
// A target that is not valid UTF-8 — a directory name on a filesystem that
// allows any bytes — is written as YAML's !!binary instead, the form yamlStr
// already gives the project field beside it. JSON replaced each invalid byte
// with U+FFFD, so the link named a project that does not exist and the note
// was reachable from nothing.
func linkStr(target string) string {
	if !utf8.ValidString(target) {
		return yamlStr("[[" + target + "]]")
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode("[[" + target + "]]"); err != nil {
		return `""`
	}
	return strings.TrimRight(b.String(), "\n")
}

func oneLine(s string) string {
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}

func nonEmpty(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}
