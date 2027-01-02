// Package entries finds single things a project recorded: one decision, one
// dead end, one open question, one problem.
//
// Checkpoints are saved whole and were only ever read whole, newest first, so
// a decision from forty sessions ago was on disk and out of reach: resume shows
// the last few checkpoints, before_you_try only looks at dead ends, and recall
// only at memories. Asked twenty questions whose answers were all recorded,
// the best of those found six. The answer is nearly always one line, so the
// line is what is searched and what is returned.
//
// A view, never a record. Entries are worked out from the checkpoints on every
// call and nothing here is stored, so there is nothing to rebuild or lose.
package entries

import (
	"database/sql"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/Coder8124/logos/internal/deadend"
	"github.com/Coder8124/logos/internal/gitstate"
	"github.com/Coder8124/logos/internal/memory"
	"github.com/Coder8124/logos/internal/session"
	"github.com/Coder8124/logos/internal/text"
	"github.com/Coder8124/logos/internal/textmatch"
	"github.com/Coder8124/logos/internal/untrusted"
)

// Kind is what an entry records.
type Kind string

const (
	Decision Kind = "decision"
	DeadEnd  Kind = "ruled out"
	Question Kind = "open question"
	Problem  Kind = "problem"
)

// Entry is one recorded thing, as its newest checkpoint worded it.
type Entry struct {
	Kind Kind `json:"kind"`
	// ID is what a checkpoint's updates call it. Status is where it stands,
	// and Note why, when it was replaced, closed or disputed.
	ID      string         `json:"id"`
	Status  session.Status `json:"status"`
	Note    string         `json:"note,omitempty"`
	Text    string         `json:"text"`
	Project string         `json:"project"`
	Agent   string         `json:"agent,omitempty"`
	When    int64          `json:"when"`
	// Source is the newest checkpoint that recorded it, and Times how many did.
	Source string `json:"source"`
	Times  int    `json:"times"`
	// Drift is set when a file a dead end names has changed since it was
	// recorded: a reason to say so, never to drop it. See MarkDrift.
	Drift *gitstate.Drift `json:"drift,omitempty"`

	ref    session.EntryRef
	commit string
	anchor string
	raw    string
	// search is Text without the field names of a typed dead end, which are in
	// every one of them and would match any question with "route" in it.
	search string
}

// Retired is whether a later session replaced or closed the entry.
func (e Entry) Retired() bool {
	return e.Status == session.StatusReplaced || e.Status == session.StatusClosed
}

// Options narrows Collect.
type Options struct {
	// DB is asked which decisions the user accepted; nil asks nobody.
	DB *sql.DB
	// Project is whose entries to read, linked worktrees included. "" reads
	// every project.
	Project string
	// Keep filters a scope's checkpoints before they are read for entries; nil
	// keeps them all. context uses it to leave out another repository that
	// shares the project's name.
	Keep func([]session.Checkpoint) []session.Checkpoint
}

// Collect reads every entry in the project's checkpoints, newest first. An
// entry carried from one checkpoint to the next is one entry, dated by the
// newest, and a dead end retired with `logos review --stale` is left out.
//
// A scope that cannot be read is an error rather than a gap: "nothing
// recorded" is what the caller says next, and it would be false. A single
// checkpoint file that cannot be read is named instead, in the second result:
// the others still answer.
func Collect(vaultDir string, opt Options) ([]Entry, []string, error) {
	if vaultDir == "" {
		return nil, nil, nil
	}
	var scopes []string
	var err error
	if strings.TrimSpace(opt.Project) == "" {
		scopes, err = session.Scopes(vaultDir)
	} else {
		scopes, err = session.WithWorktrees(vaultDir, opt.Project)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("listing checkpoints: %w", err)
	}

	type key struct{ project, kind, text string }
	at := map[key]int{}
	var out []Entry
	var unread []string
	// Where entries stand is worked out from a project's whole history, before
	// Keep: what one checkpoint closed is closed whoever is asking.
	hists := map[string][]session.Checkpoint{}
	whole := map[string][]session.Checkpoint{}
	for _, sc := range scopes {
		hist, err := session.History(vaultDir, sc, 0)
		if err != nil {
			return nil, nil, fmt.Errorf("reading %s's checkpoints: %w", sc, err)
		}
		unread = append(unread, session.Skipped(vaultDir, sc, hist)...)
		base, _, _ := strings.Cut(sc, "/")
		hists[sc], whole[base] = hist, append(whole[base], hist...)
	}
	// Asked from inside a linked worktree, the rest of the project is not
	// listed but still counts: the session that closed an entry recorded here
	// may have worked in the main checkout.
	if base, _, linked := strings.Cut(opt.Project, "/"); linked {
		rest, err := session.WithWorktrees(vaultDir, base)
		if err != nil {
			return nil, nil, fmt.Errorf("listing checkpoints: %w", err)
		}
		for _, sc := range rest {
			if _, read := hists[sc]; read {
				continue
			}
			hist, err := session.History(vaultDir, sc, 0)
			if err != nil {
				return nil, nil, fmt.Errorf("reading %s's checkpoints: %w", sc, err)
			}
			whole[base] = append(whole[base], hist...)
		}
	}
	standings := map[string]session.Standings{}
	for base, all := range whole {
		accepted, err := Accepted(opt.DB, base)
		if err != nil {
			return nil, nil, err
		}
		answers, err := session.Answers(vaultDir, base)
		if err != nil {
			return nil, nil, err
		}
		standings[base] = session.StandingsOf(all, accepted, answers...)
	}
	for _, sc := range scopes {
		hist := hists[sc]
		if opt.Keep != nil {
			hist = opt.Keep(hist)
		}
		if len(hist) == 0 {
			continue
		}
		reviews, err := session.Reviews(vaultDir, sc)
		if err != nil {
			return nil, nil, fmt.Errorf("reading %s's review verdicts: %w", sc, err)
		}
		project, _, _ := strings.Cut(sc, "/")
		for _, c := range hist {
			add := func(kind Kind, k string, e Entry) {
				e.ref = session.EntryRef{Kind: session.EntryKind(kind), Key: k}
				e.Kind, e.Project, e.Agent, e.When, e.Source, e.Times = kind, project, c.Agent, c.TS, c.Slug, 1
				id := key{project, string(kind), k}
				i, seen := at[id]
				if !seen {
					at[id] = len(out)
					out = append(out, e)
					return
				}
				n := out[i].Times + 1
				if out[i].Source == c.Slug {
					n-- // said twice in one checkpoint is still one source
				}
				// Two worktrees are read one after the other, so the later
				// scope can hold the newer copy.
				if e.When > out[i].When {
					out[i] = e
				}
				out[i].Times = n
			}
			for _, d := range c.Decisions {
				plain(add, Decision, d, session.DecisionKey(d))
			}
			for _, q := range c.Questions {
				plain(add, Question, q, session.ReviewKey(q))
			}
			for _, b := range c.Blockers {
				plain(add, Problem, b, session.ReviewKey(b))
			}
			for _, f := range c.Failed {
				if !session.IsDeadEnd(f) {
					continue
				}
				k := session.ReviewKey(f)
				retired, commit := reviews[k].For(c.TS, c.Git.Commit)
				if retired {
					continue
				}
				rec := deadend.ParseRecord(textmatch.Flatten(f))
				e := Entry{Text: rec.Route, search: rec.Route, commit: commit, anchor: rec.Anchor, raw: rec.Raw}
				if rec.Typed() {
					if rec.Observation != "" {
						e.Text += " — " + rec.Observation
					}
					if rec.Alternative != "" {
						e.Text += "; instead: " + rec.Alternative
					}
					e.search = strings.Join([]string{rec.Route, rec.Observation, rec.Alternative}, " ")
				}
				add(DeadEnd, k, e)
			}
		}
	}
	for i := range out {
		st := standings[out[i].Project]
		s := st.Of(out[i].ref)
		if s == nil {
			continue
		}
		out[i].ID, out[i].Status, out[i].Note = s.ID, s.Status, st.Note(s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].When != out[j].When {
			return out[i].When > out[j].When
		}
		return out[i].Source > out[j].Source
	})
	return out, unread, nil
}

// Accepted is the decisions of a project, by session.DecisionKey, that the
// user accepted in review.
func Accepted(db *sql.DB, project string) (map[string]bool, error) {
	if db == nil {
		return nil, nil
	}
	texts, err := memory.AcceptedDecisions(db, project)
	if err != nil {
		return nil, fmt.Errorf("reading which decisions were accepted: %w", err)
	}
	out := map[string]bool{}
	for _, t := range texts {
		out[session.DecisionKey(t)] = true
	}
	return out, nil
}

// Standings is where every entry of a project stands, with what the user
// accepted in review taken into account.
func Standings(db *sql.DB, vaultDir, project string) (session.Standings, error) {
	base, _, _ := strings.Cut(project, "/")
	accepted, err := Accepted(db, base)
	if err != nil {
		return session.Standings{}, err
	}
	return session.ReadStandings(vaultDir, base, accepted)
}

// RenderConversation is session.RenderConversation with every entry marked as
// the whole project has it: what the user accepted, and what another
// conversation replaced, are not in this one's checkpoints.
func RenderConversation(db *sql.DB, vaultDir, project string, c session.Conversation) string {
	st, err := Standings(db, vaultDir, project)
	if err != nil {
		return session.RenderConversation(project, c, session.StandingsOf(c.Chain, nil)) +
			fmt.Sprintf("\n_Could not work out which entries the rest of the project replaced or closed (%s), so only this conversation's own updates are marked._\n", untrusted.Inline(err.Error()))
	}
	return session.RenderConversation(project, c, st)
}

func plain(add func(Kind, string, Entry), kind Kind, raw, key string) {
	if session.IsPlaceholder(raw) {
		return
	}
	t := textmatch.Flatten(raw)
	add(kind, key, Entry{Text: t, search: t})
}

// MarkDrift notes which dead ends name a file that has changed in the
// repository at dir since they were recorded. For the few about to be shown:
// it costs a git call per named file.
func MarkDrift(es []Entry, dir string) {
	a := gitstate.NewAnchors(dir)
	if a == nil {
		return
	}
	for i := range es {
		if es[i].Kind != DeadEnd {
			continue
		}
		if d, ok := a.SinceAnchor(es[i].commit, es[i].anchor, es[i].raw); ok {
			es[i].Drift = &d
		}
	}
}

// LineCap is how long one entry's text runs before it is cut. Five entries are
// meant to cost about what one paragraph does; a few recorded ones are a page.
const LineCap = 400

// Line renders an entry as one bullet: what kind, its ID, when, the words, and the
// checkpoint they came from. here is the project asked about, so an entry from
// another one says so. Inline, because it is some earlier agent's text and one
// with a newline and a heading in it would read as Logos's own.
func (e Entry) Line(here string, limit int) string {
	when := "undated"
	if e.When > 0 {
		when = time.Unix(e.When, 0).Format("2006-01-02")
	}
	from := ""
	if e.Project != here {
		from = ", from " + untrusted.Inline(e.Project)
	}
	seen := ""
	if e.Times > 1 {
		seen = fmt.Sprintf(", newest of %d", e.Times)
	}
	kind, status := string(e.Kind), ""
	if e.ID != "" {
		kind += " " + e.ID
	}
	if e.Status != "" && e.Status != session.StatusNew {
		status = ", " + string(e.Status)
	}
	line := fmt.Sprintf("- (%s, %s%s%s) %s [checkpoint %s%s]", kind, when, status, from,
		text.Ellipsize(untrusted.Inline(e.Text), limit), untrusted.Inline(path.Base(e.Source)), seen)
	if e.Note != "" {
		line += " ⚠ " + untrusted.Inline(e.Note)
	}
	if e.Drift != nil {
		line += " ⚠ " + untrusted.Inline(e.Drift.Note())
	}
	return line
}
