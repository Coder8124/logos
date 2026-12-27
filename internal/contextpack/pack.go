// Package contextpack assembles everything needed to work on something into
// one bundle.
//
// It sits above the retrieval systems rather than beside them. memory, index,
// graph, secretary, and session each already answer one question well; what was
// missing was the thing that decides *which* of them to ask for a given task, in
// what proportion, and how to spend a fixed token budget across the answers.
// That judgement does not belong in the MCP server — which should stay an
// adapter — nor in internal/project, which would have to import half the repo.
//
// The distinction that matters: recall answers "what do you know about X", and
// this answers "give me what I need to do X". The second is not a longer version
// of the first. It includes where the last agent stopped, what they ruled out,
// what is still open, and the actual text of the notes involved — and it leaves
// things out on purpose, because the consumer has a finite context window.
package contextpack

import (
	"cmp"
	"database/sql"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Coder8124/logos/internal/auto"
	"github.com/Coder8124/logos/internal/deadend"
	"github.com/Coder8124/logos/internal/entries"
	"github.com/Coder8124/logos/internal/gitstate"
	"github.com/Coder8124/logos/internal/graph"
	"github.com/Coder8124/logos/internal/index"
	"github.com/Coder8124/logos/internal/memory"
	"github.com/Coder8124/logos/internal/project"
	"github.com/Coder8124/logos/internal/provider"
	"github.com/Coder8124/logos/internal/scope"
	"github.com/Coder8124/logos/internal/secretary"
	"github.com/Coder8124/logos/internal/session"
	"github.com/Coder8124/logos/internal/textmatch"
	"github.com/Coder8124/logos/internal/when"
)

// A Request is what the caller is trying to do. Task is the important field:
// "continue the MCP implementation" retrieves differently from the project name
// alone, because it says which corner of the project matters right now.
type Request struct {
	Task string
	// Hint narrows the scope: a project name, a file path, or a topic. Optional
	// — if empty, the task text is matched against known projects.
	Hint string
	// Worktree is the linked git worktree the agent is standing in, empty in a
	// main checkout. It narrows continuity and nothing else: a worktree is the
	// same repository and so has the same memory, but its own uncommitted work
	// and its own place to have stopped.
	Worktree string
	// Dir is the directory the agent is standing in, when the project was named
	// after it. Empty turns off the check that a checkpoint came from the same
	// repository, which is right for a caller asking about a project by name
	// from somewhere else.
	Dir string
	// Agent is who is reading, when the caller knows. It is only used to say
	// that somebody else did the verifying: within one toolchain that reads as
	// redundancy, and across two it is the difference between "this was
	// established" and "another tool established this".
	Agent string
	// Budget is the approximate token ceiling for the rendered pack. 0 means
	// DefaultBudget.
	Budget int
	// Now is the clock the task's time expressions are resolved against. Zero
	// means the wall clock. It exists so "what was I working on last month" is
	// testable, and because a benchmark and a replay both need to ask the
	// question as of a moment that is not this one.
	Now int64
	// Since is an explicit time window, for a caller that wants one without
	// phrasing it into Task. SinceInferred (the zero value) defers to whatever
	// Task's own words parse to, and otherwise to a window inferred from the
	// gap since the last checkpoint — never to no window at all, so a cold
	// return still gets the history it needs without being asked.
	Since Since
	// Entries asks for the single decisions, dead ends, questions and problems
	// that bear on Task, ahead of everything else, and lets a plain question be
	// answered by them without the stopping place. Off for a resume, which asks
	// for that stopping place and nothing else.
	Entries bool
}

// Since names an explicit time window a caller can ask for directly, instead
// of relying on a phrase inside Task. It exists because the phrase parser in
// package when is deliberately narrow — it recognises a fixed set of English
// shapes and nothing else — and an agent or a UI control needs a knob that
// always works.
type Since string

const (
	// SinceInferred is the zero value: no explicit window was asked for. Task's
	// own words still take precedence when they parse to one; failing that, the
	// pack infers a window from the gap since the last checkpoint.
	SinceInferred Since = ""
	SinceDay      Since = "day"
	SinceWeek     Since = "week"
	SinceMonth    Since = "month"
	SinceQuarter  Since = "quarter"
	SinceYear     Since = "year"
	// SinceAll explicitly disables windowing — the override for "no, I really
	// do want the whole history", which inference alone can never produce.
	SinceAll Since = "all"
)

// A Pack is everything relevant to one task, gathered from every store, ready to
// be rendered into a model's context window.
type Pack struct {
	Task    string           `json:"task"`
	Hint    string           `json:"hint"`
	Project *project.Project `json:"project,omitempty"`
	// Worktree is the linked worktree continuity was read from, if any, and
	// Inherited says the checkpoint below came from the project rather than
	// from this worktree — a distinction the render has to make out loud.
	Worktree  string `json:"worktree,omitempty"`
	Inherited bool   `json:"inherited,omitempty"`
	// OtherRepo names the repository the project's latest checkpoint came from
	// when it is not the one the agent is in, and so was not handed over.
	OtherRepo string `json:"other_repo,omitempty"`
	// Unread names checkpoint files newer than the one handed over that were
	// passed over as empty or torn, so the render can say the checkpoint below
	// is the latest that could be read, not the latest written.
	Unread []string `json:"unread,omitempty"`
	// Stranded is the folder this project's history was read from because it
	// is still where logos 0.5.6 filed a name with a symbol in it (#368). The
	// render names it and the rename that moves it: the folder may hold
	// another project's history as well, which only the user can judge.
	Stranded string `json:"stranded,omitempty"`
	// Split is the folder the history was read from until the project's own
	// folder got a checkpoint nobody announced — see session.Split.
	Split string `json:"split,omitempty"`
	// strandedFor is the scope Stranded and Split were found for, which is the
	// project's own when a worktree inherited its history, not Continuity().
	strandedFor string
	// Drifted is where the tree stands now, filled in only when it is not where
	// the checkpoint below says it was. "Repository was: memory/bugfix ·
	// fcd0331" is a claim about a moment that may be forty commits gone, and
	// until this was rendered the pack printed it with nothing to compare it
	// against — though the sha was in hand and the tree was one rev-parse away.
	Drifted *gitstate.State `json:"drifted,omitempty"`
	// RulingDrift holds, by normalizeKey of the ruling's text, the dead ends
	// whose named files changed after the commit they were recorded at. Kept
	// in the pack rather than dropped: a ruling about a rewritten file may
	// still hold, and the reader is the one who can tell — but only if it is
	// told the file moved.
	RulingDrift map[string]*gitstate.Drift `json:"ruling_drift,omitempty"`
	// RulingSources holds, by normalizeKey of the ruling's text, the pointer to
	// the transcript turns it came from — "source: turns 41-63 of session …".
	// Kept beside the pack and drawn at render time, never written into a
	// checkpoint: the dead-end collector re-reads those and would take the
	// pointer for a new ruling.
	RulingSources map[string]string `json:"ruling_sources,omitempty"`
	// Retired is how many rulings were left out because a person retired
	// them with `logos review --stale` — said, so a handoff that is suddenly
	// shorter does not read as rulings lost.
	Retired int `json:"retired,omitempty"`
	// Settled is how many entries were left out because a later session's
	// updates replaced or closed them; SettledErr is why that could not be
	// worked out, in which case everything is handed over as recorded.
	Settled    int   `json:"settled,omitempty"`
	SettledErr error `json:"-"`
	standings  session.Standings
	// Reader is who asked, when the caller said. See Request.Agent.
	Reader string `json:"reader,omitempty"`
	// NoDistilOffer is the distil switch turned off: an auto record still
	// shows, without the line offering its transcript to read.
	NoDistilOffer bool `json:"-"`

	// Checkpoint is where the last agent stopped on this project, and Working is
	// what has been recorded since without being committed. Together they are the
	// answer to "where were we", which no amount of semantic recall provides.
	Checkpoint *session.Checkpoint `json:"checkpoint,omitempty"`
	Working    []session.Note      `json:"working,omitempty"`
	// History is earlier checkpoints on the same project. Only their ruled-out
	// approaches are used — see Build.
	History []session.Checkpoint `json:"history,omitempty"`
	// Revived is what reviveRelevant brought back from checkpoints past
	// History's reach because the task reaches them; ReviveConsidered counts
	// the distinct older rulings it weighed, and ReviveLexical says the
	// weighing was by keyword alone, which the render states rather than
	// leaving a reader to assume an embedding model looked. ReviveEmbedErr is
	// why the model was not used when one was configured, ReviveErr why
	// nothing was weighed at all: both are said, since a search that failed
	// and one that found nothing must not read alike.
	Revived          []Revived `json:"revived,omitempty"`
	ReviveConsidered int       `json:"-"`
	ReviveLexical    bool      `json:"-"`
	ReviveEmbedErr   error     `json:"-"`
	ReviveErr        error     `json:"-"`
	// Cost is what the checkpoint's ruled-out approaches took to learn, nil
	// when the record holds no number for it; see loadRulingCost.
	Cost *RulingCost `json:"-"`
	// historyScope is the scope History was read from, which an inherited
	// worktree pack does not share with p.Continuity.
	historyScope string
	// Intent is why Checkpoint's task matters, and IntentFrom the earlier
	// checkpoint that said so when Checkpoint itself did not. Resolved in Build
	// rather than from History because History stops at checkpointDepth, and a
	// reason stated once at a task's start is older than that by its fifth save.
	Intent     string      `json:"intent,omitempty"`
	IntentFrom *IntentFrom `json:"intent_from,omitempty"`

	// Notes is vault content — the actual prose, not just titles. Hits reached
	// through the graph rather than matched directly carry Via.
	Notes []index.Hit `json:"notes"`

	Preferences []memory.Memory `json:"preferences"`
	Related     []memory.Memory `json:"related"`
	// Pinned holds memories the user marked always-include (see memory.Pin).
	// They bypass ranking entirely — see spendMemories — which is the whole
	// difference between a pin and simply having high salience.
	Pinned []memory.Memory `json:"pinned,omitempty"`
	// Promoted holds the project's decisions that held across checkpoints and
	// became memory (see ops.PromoteDecisions), and PromotedFrom how many
	// checkpoints recorded each, by id. They are listed with the decisions,
	// once, in place of the checkpoint lines they came from.
	Promoted     []memory.Memory `json:"promoted,omitempty"`
	PromotedFrom map[int64]int   `json:"-"`
	// PromotedErr is why the promoted decisions, or their counts, could not
	// be read: said where they would have been, so a missing standing
	// decision reads as a failure and not as a project that has none.
	PromotedErr error                  `json:"-"`
	OpenLoops   []secretary.Commitment `json:"open_loops"`

	// Superseded holds recalled memories a later statement replaced. They are
	// kept out of the answer but reported, so the agent knows the value moved
	// rather than seeing one figure and assuming it was always so.
	Superseded []memory.Memory `json:"superseded,omitempty"`
	// Conflicts names sources that disagree and cannot be ordered. Unlike
	// supersession this resolves nothing — it says so out loud instead.
	Conflicts []string `json:"conflicts,omitempty"`

	// Window is the span of time the task asked about, when it asked about one,
	// and OutOfWindow counts what was set aside for falling outside it. The
	// count is rendered and the contents are not: an item excluded for being the
	// wrong date does not become less wrong for being listed, and reprinting it
	// would undo the filter. The number is there so the agent knows a filter ran
	// and can ask again without one.
	Window      *when.Window `json:"window,omitempty"`
	OutOfWindow int          `json:"out_of_window,omitempty"`
	// WindowEmpty is set when the window matched nothing dated, in which case the
	// filter was abandoned rather than applied and the pack holds everything it
	// gathered.
	WindowEmpty bool `json:"window_empty,omitempty"`
	// CheckpointOutside is set when a window was applied but the checkpoint,
	// which is never filtered, is not in it. Without it the line above a
	// checkpoint from today read as if that checkpoint were from the period
	// asked about.
	CheckpointOutside bool `json:"checkpoint_outside_window,omitempty"`
	// WindowInferred says Window came from neither a task phrase nor an
	// explicit Since, but from the gap since the last checkpoint — the reader
	// gets told this rather than mistaking a guess for something asked for.
	WindowInferred bool `json:"window_inferred,omitempty"`

	// Entries are the recorded lines that bear on the task, best first, from
	// the project's whole history; see findEntries. EntriesNone says there was
	// a history and nothing in it matched, EntriesErr that it could not be read,
	// and EntriesModelErr that only keywords were used though a model was
	// configured.
	Entries         []entries.Entry `json:"entries,omitempty"`
	EntriesNone     bool            `json:"-"`
	EntriesErr      error           `json:"-"`
	EntriesModelErr error           `json:"-"`
	// EntriesUnread names checkpoint files the search could not read and Unread
	// does not already name.
	EntriesUnread []string `json:"-"`
	// EntriesInWindow is set when the entries come from the period the task
	// named, which can hold some when nothing else in the pack does.
	EntriesInWindow bool `json:"-"`
	// AnswerOnly is set when the task is a question the entries answer. The
	// checkpoint, uncommitted notes and project summary are then left out of
	// the render, and it says so: they are most of the cost and none of the
	// answer.
	AnswerOnly bool `json:"answer_only,omitempty"`

	// Sources lists what actually made it into the render, so the consumer can
	// cite rather than paraphrase.
	Sources []string `json:"sources"`
	// Excluded names what the budget dropped. An agent that can see what it did
	// not get can ask for more, which is strictly better than not knowing.
	Excluded []string `json:"excluded"`
	Budget   Budget   `json:"budget"`
}

// Empty reports that retrieval found nothing at all — not "nothing that
// answers the task", which renderGaps already says, but nothing whatsoever.
//
// The render is written for the agent that consumes it, and for an agent an
// empty pack is still a useful answer: it says do not infer, nothing is here.
// For a person running `logos resume` as their first command after setup, the
// same output is a page of scaffolding around a void, and it reads like a
// broken install rather than an empty vault. Callers use this to tell the two
// audiences apart.
func (p *Pack) Empty() bool {
	return p.Checkpoint == nil && p.Project == nil &&
		len(p.Working) == 0 && len(p.History) == 0 && len(p.Notes) == 0 &&
		len(p.Preferences) == 0 && len(p.Related) == 0 && len(p.Pinned) == 0 &&
		len(p.OpenLoops) == 0 && len(p.Superseded) == 0 && len(p.Entries) == 0 && p.EntriesErr == nil &&
		// Not empty: a checkpoint was set aside, and a caller that prints
		// "nothing recorded" instead would hide that two repositories share
		// this name.
		p.OtherRepo == "" && len(p.Unread) == 0 && p.Stranded == "" && p.Split == ""
}

const (
	maxPrefs   = 8
	maxRelated = 10
	maxNotes   = 12
	maxListed  = 8
	// checkpointDepth is how far back continuity reaches: the current
	// checkpoint plus a few predecessors' dead ends. Deep enough for a chain of
	// handoffs, shallow enough that a long-running project does not spend its
	// whole budget on archaeology.
	checkpointDepth = 4
)

// Build gathers candidates from every store. It deliberately over-gathers: what
// survives is decided at render time by the budget, because how much fits
// depends on how long each piece turns out to be.
//
// Everything here degrades rather than fails. A vault with no project notes, no
// embedding model, or no checkpoints still produces a useful pack — a memory
// layer that errors because you asked about something it doesn't know is worse
// than useless, it is untrustworthy.
func Build(ix *index.Index, embed *provider.Provider, embedModel string, req Request) (Pack, error) {
	db := ix.DB
	p := Pack{Task: req.Task, Hint: req.Hint, Worktree: req.Worktree, NoDistilOffer: !auto.On(ix.Vault, auto.Distil)}
	p.Budget.Limit = req.Budget
	if p.Budget.Limit <= 0 {
		p.Budget.Limit = DefaultBudget
	}

	p.Project = resolve(db, req)

	// The query both retrieval arms see. Task first: it carries the intent, and
	// the project name alone would pull the project's centre of mass rather than
	// the corner being worked on.
	query := strings.TrimSpace(req.Task + " " + req.Hint)
	if p.Project != nil {
		query = strings.TrimSpace(query + " " + p.Project.Name)
	}

	// Where the last agent stopped. Read from the vault, so it works even on a
	// freshly rebuilt index.
	//
	// Scoped by the hint when no project note resolved, because continuity must
	// not depend on the vault having been curated. An agent working through MCP
	// may leave checkpoints on a project that never got a note of its own — and
	// the checkpoint is itself the evidence that the project exists.
	// The latest checkpoint, and what earlier ones ruled out.
	//
	// History matters because dead ends accumulate across handoffs, not within
	// them. On the third agent of a chain, the approach the *first* one killed
	// is still dead and still expensive to rediscover — and it lives in a file
	// that agent never wrote and the current checkpoint does not mention. Only
	// the failures are carried forward: the rest of an old checkpoint is stale
	// narration, but "we tried this and it did not work" does not expire.
	//
	// Read from the worktree's scope when there is one, and only from the
	// project's when that turns up nothing. A worktree created this morning has
	// no checkpoint of its own, and the repository's last one is still the best
	// account of where the codebase stands — but it is the *project's*, so it is
	// marked inherited and the render says so. The moment the worktree writes
	// its own, this stops looking outside it, which is the whole point: two
	// parallel trees must not hand each other their stopping places.
	var reviews map[string]session.Review
	if scope := p.Continuity(); scope != "" && ix.Vault != "" {
		all, err := session.History(ix.Vault, scope, session.UpdatesReach)
		// A worktree whose checkpoints only update earlier entries has no
		// stopping place of its own yet: they are kept aside, for the decisions
		// they recorded, and the project's is still what it inherits.
		var updates []session.Checkpoint
		if p.Worktree != "" && !hasWork(all) {
			own, ownErr := all, err
			if all, err = session.History(ix.Vault, p.scope(), session.UpdatesReach); err == nil && (hasWork(all) || len(own) == 0 && len(all) > 0) {
				p.Inherited = true
				scope, updates = p.scope(), own
			} else if len(own) > 0 {
				all, err = own, ownErr
			}
		}
		// The verdicts are read from the scope the rulings were, so an
		// inherited ruling a person retired on the project stays retired in
		// the worktree that inherits it. An unreadable file is no verdicts:
		// the rulings are then handed over as they were recorded, which is
		// the state before anyone reviewed them, not a wrong one.
		reviews, _ = session.Reviews(ix.Vault, session.HistoryScope(ix.Vault, scope))
		// Read before sameRepository filters: a newer checkpoint from another
		// repository is set aside on purpose and said by renderOtherRepo, not
		// a file that could not be read.
		if err == nil {
			var shown *session.Checkpoint
			if len(all) > 0 {
				shown = &all[0]
			}
			p.Unread = session.SkippedAhead(ix.Vault, scope, shown)
			p.Stranded = session.Stranded(ix.Vault, scope)
			p.Split = session.Split(ix.Vault, scope)
			p.strandedFor = scope
		}
		if err == nil && len(all) > 0 && req.Dir != "" {
			all, p.OtherRepo = sameRepository(all, req.Dir)
		}
		if err == nil && len(updates) > 0 {
			all = append(updates, all...)
			slices.SortStableFunc(all, func(a, b session.Checkpoint) int { return cmp.Compare(b.TS, a.TS) })
		}
		if err == nil && len(all) > 0 {
			p.Checkpoint, p.History = stoppedAt(all)
			p.historyScope = scope
			p.resolveIntent(ix.Vault, scope)
		}
	}
	p.Reader = req.Agent
	p.noteDrift(req.Dir)
	p.applyReviews(reviews)
	p.applyUpdates(db, ix.Vault)
	p.markRulings(req.Dir, reviews)
	p.sourceRulings(ix.Vault)
	// Uncommitted notes get no such fallback. A checkpoint is a finished record
	// of where the codebase was; an open note is another agent's live work in
	// another tree, and presenting that as this session's own progress is
	// exactly the wrong handoff worktree scoping exists to prevent.
	if scope := p.Continuity(); scope != "" {
		if notes, err := session.Uncommitted(db, scope); err == nil {
			p.Working = notes
		}
	}

	// Vault prose. This is the piece context_pack never had: it listed a
	// project's files but never the content, so an agent still had to go read
	// them one by one.
	//
	// Not guarded on embed: HybridSearch ranks by keyword alone without one.
	// Guarding here emptied this section, and the memories below, on every
	// machine with no model runtime — the default state of a fresh install.
	if query != "" {
		// Over-fetched because the scoping below drops hits, and a pack that
		// asked for exactly maxNotes would come back short by however many
		// belonged to somebody else.
		if hits, err := ix.HybridSearch(embed, embedModel, query, maxNotes*3); err == nil {
			hits = p.withoutForeignProjects(withoutOwnSections(hits))
			if len(hits) > maxNotes {
				hits = hits[:maxNotes]
			}
			p.Notes = hits
		}
	}
	p.Notes = interleave(p.Notes, p.graphReach(db))

	if prefs, err := memory.Surface(db, []memory.Kind{memory.Preference}, maxPrefs); err == nil {
		for _, m := range prefs {
			if m.Project == "" { // global preferences apply everywhere
				p.Preferences = append(p.Preferences, m)
			}
		}
	}
	if query != "" {
		// Scoped, not global: Recall ranks the whole vault by similarity alone,
		// so a fact from an unrelated project with the right vocabulary
		// outranks one from this project with the wrong phrasing. Measured on a
		// six-project scratch vault: 7 of 12 "related" memories for one
		// project's resume were another project's facts, spending ~40% of the
		// section's budget on noise the caller never asked about.
		//
		// The checkpoint's next step joins the query because recall only
		// returns memories the query reaches, and the one that matters most on
		// a resume is often the user's later "we are not doing that" — which
		// shares nothing with a task like "continue the BOM work". Unrecalled,
		// it cannot mark the plan as overtaken, and the pack hands over a plan
		// the user already killed.
		memQuery := query
		if p.Checkpoint != nil && p.Checkpoint.Next != "" {
			memQuery = strings.TrimSpace(query + " " + p.Checkpoint.Next)
		}
		if mems, err := memory.RecallInProject(db, embed, embedModel, memQuery, p.scope(), maxRelated); err == nil {
			p.Related, p.Superseded = supersede(req.Task, mems)
		}
	}
	// Pinned memories are not retrieved, they are asserted: fetched
	// unconditionally, independent of query and embedding model, because a
	// user who pinned something wants it present whether or not this
	// particular task happens to be relevant to it. No embed, no query, no
	// project resolved — none of that should be able to make a pin disappear.
	if pinned, err := memory.Pinned(db, p.scope()); err == nil {
		p.Pinned = pinned
	}
	// The memories are measured the way the rulings were above, against the
	// same directory: a decision whose named file has moved is still handed
	// over, with the same "may".
	memory.MarkDrift(p.Preferences, req.Dir)
	memory.MarkDrift(p.Related, req.Dir)
	memory.MarkDrift(p.Pinned, req.Dir)
	p.OpenLoops = openLoops(db, p.Project)
	p.applyWindow(req)
	p.findEntries(ix, embed, embedModel, req)
	// One read of the deeper history for both of its uses, filtered to this
	// repository the way the checkpoint was: another repository under the
	// same name neither hands over its rulings nor counts as a session that
	// hit this one's dead ends. DecisionWindow is the depth "Decided earlier"
	// already reads, so neither reaches further back than the pack does.
	var earlier []session.Checkpoint
	if p.historyScope != "" && ix.Vault != "" {
		all, err := session.History(ix.Vault, p.historyScope, session.DecisionWindow)
		if err != nil {
			p.ReviveErr = err
		} else if req.Dir != "" {
			all, _ = sameRepository(all, req.Dir)
		}
		earlier = all
	}
	// After the window, so the render can say which revived rulings are from
	// outside it.
	p.reviveRelevant(ix, embed, embedModel, query, req, reviews, earlier)
	p.loadRulingCost(earlier)
	// After the window: a decision that held is standing, like a pin, and a
	// date filter does not make it any less decided.
	p.loadPromoted(db, ix.Vault)
	// After the window, not the other way: a path the tree view pinned is
	// asserted the same way a pinned memory is (see the comment on Pinned
	// above) — it must survive a date filter it was never asked to pass, the
	// same reason Pinned itself sits outside applyWindow's reach.
	if ix.Vault != "" {
		if rules, err := LoadPathRules(ix.Vault); err == nil {
			p.applyPathRules(ix, rules)
		}
	}
	// After the window, not before: a note the window sets aside still shows up
	// in a disagreement computed against the unfiltered list, citing a source
	// that has already left the pack the reader actually gets.
	p.Conflicts = contradictions(p.Notes)

	return p, nil
}

// applyWindow narrows the pack to the span of time the task asked about.
//
// This is the one question ranked retrieval cannot answer by matching. Nobody
// writes "five weeks ago" in a note; they write what they did, on a day that
// turns out to be five weeks back, and only a clock connects the two. Without
// this the pack answers "what was I working on last month" with everything it
// has, newest first — which is not a bad answer to that question so much as an
// answer to a different one.
//
// Two rules keep a mis-parsed phrase from being destructive. Preferences are
// never filtered, because a preference is not an event: "I like proposals as
// bullet points" does not stop applying because it was recorded in June. And if
// the window empties every dated section, it is abandoned entirely and the pack
// says so — a question about a period with nothing in it should be told that,
// not handed a blank page.
func (p *Pack) applyWindow(req Request) {
	now := time.Now()
	if req.Now > 0 {
		now = time.Unix(req.Now, 0)
	}
	// An English phrase in the task is an explicit human statement and always
	// wins over Since, which is a knob a caller set without necessarily
	// meaning to override wording the user actually typed.
	w, ok := when.Parse(req.Task, now)
	if !ok {
		switch req.Since {
		case SinceAll:
			return
		case SinceInferred:
			since := inferSince(p.Checkpoint, now)
			if since == SinceAll {
				return
			}
			w, ok = when.Trailing(string(since), now)
			if !ok {
				return
			}
			p.WindowInferred = true
		default:
			w, ok = when.Trailing(string(req.Since), now)
			if !ok {
				return
			}
		}
	}

	notes := make([]index.Hit, 0, len(p.Notes))
	for _, h := range p.Notes {
		if w.Contains(h.FirstSeen) {
			notes = append(notes, h)
		}
	}
	working := make([]session.Note, 0, len(p.Working))
	for _, n := range p.Working {
		if w.Contains(n.TS) {
			working = append(working, n)
		}
	}
	related := make([]memory.Memory, 0, len(p.Related))
	for _, m := range p.Related {
		if w.Contains(m.Created) {
			related = append(related, m)
		}
	}

	dropped := (len(p.Notes) - len(notes)) + (len(p.Working) - len(working)) + (len(p.Related) - len(related))
	// The period is empty only if the checkpoint is outside it too: calling it
	// empty printed "nothing recorded" above a checkpoint from that very day,
	// and an inferred window is sized from that checkpoint. Not calling it
	// empty when nothing dated was dropped printed "everything recorded falls
	// inside it" above a checkpoint from five weeks after it. Either way,
	// suppressing the whole pack would answer neither, so the filter stands down.
	inside := p.Checkpoint != nil && w.Contains(p.Checkpoint.TS)
	if !inside && len(notes) == 0 && len(working) == 0 && len(related) == 0 {
		p.Window, p.WindowEmpty = &w, true
		return
	}
	p.CheckpointOutside = p.Checkpoint != nil && !inside

	p.Notes, p.Working, p.Related = notes, working, related
	p.Window, p.OutOfWindow = &w, dropped
}

// inferSince guesses how far back a cold call should look, from the gap since
// the checkpoint already loaded onto this pack — never from a separate query,
// so the guess and the invariant that everything durable comes from the vault
// stay the same fact. checkpoint is nil exactly when session.History found
// nothing on disk for this scope, which is indistinguishable from "no gap to
// reason about" and gets the same answer as a cold return: the whole history.
//
// The table is a bet about why an agent is calling at all: within a few hours
// it is almost certainly a sibling session or a resumed one and a day is
// plenty; within a week it is the same thread picked back up after a night or
// a weekend and a month gives it room; past a week the return is cold enough
// that recency stops being a reasonable prior and history is the point of
// asking.
func inferSince(checkpoint *session.Checkpoint, now time.Time) Since {
	if checkpoint == nil || checkpoint.TS == 0 {
		return SinceAll
	}
	gap := now.Sub(time.Unix(checkpoint.TS, 0))
	switch {
	case gap < 4*time.Hour:
		return SinceDay
	case gap < 7*24*time.Hour:
		return SinceMonth
	default:
		return SinceAll
	}
}

// withoutOwnSections keeps out of the vault-prose arm the two things that
// already have a section of their own: checkpoints and memories.
//
// Checkpoints are markdown in the vault, which is what makes them durable — and
// also means ordinary retrieval finds them, as files, with no idea what they
// are. Two things went wrong when it did.
//
// Another project's checkpoint came back as ordinary context: asked to resume
// one piece of work, the search arm cheerfully supplied a different one's
// ruled-out approaches, and nothing told the agent they belonged elsewhere.
//
// Worse, *this* project's checkpoint came back too — the same file already
// rendered above, but raw. That quietly undid the reasoning applied to it:
// a next step withdrawn by a later decision was suppressed in the checkpoint
// section and then printed verbatim two sections down, straight out of the
// file. Retrieval had no way to know the plan had been called off.
//
// So the whole directory is excluded here. Continuity has its own section and
// its own rules; letting the raw file in through a second door bypasses them.
//
// Memories are excluded for the identical reason, one door over. They are rows,
// not files, but index.memoryHits injects them into the same hit stream so that
// `logos search` and `logos ask` can find a remembered fact — and a pack was
// then rendering each matched memory twice: once here as bare prose under "From
// the vault", and again under "What you've told me" with the kind, date, source
// and confidence that say how much to trust it. The bare copy is the worse one
// and it came first. It also bypassed the reasoning the memories section
// applies — project scoping, supersession, the pin tier — so a fact a later one
// had superseded was suppressed below and printed verbatim above, exactly the
// checkpoint failure described a paragraph up.
// withoutForeignProjects drops vault prose filed under a project other than
// the one being asked about.
//
// Every other arm of this pack is scoped — session.History, session.Uncommitted,
// memory.RecallInProject, memory.Pinned — and this one was not, so the "From
// the vault" section ranked the whole vault by similarity to the task alone.
// The sibling call below the memories arm records what that costs when it was
// measured there: 7 of 12 "related" memories for one project's resume were
// another project's facts. The notes arm never got the same treatment.
//
// Shared prose — a topic, a decision, a person — has no owner and stays. So
// does everything, when no project was resolved at all: an unscoped pack is
// asking about the whole vault and must still be answered from it.
//
// graphReach is the deliberate exception and runs after this: it crosses
// projects on purpose and labels every note it pulls in as reached rather than
// matched.
func (p Pack) withoutForeignProjects(hits []index.Hit) []index.Hit {
	if p.Project == nil || p.Project.Slug == "" {
		return hits
	}
	out := hits[:0]
	for _, h := range hits {
		if owner := projectOwner(h); owner != "" && owner != p.Project.Slug {
			continue
		}
		out = append(out, h)
	}
	return out
}

// projectOwner names the project a note is filed under, and "" for prose that
// belongs to no single one. A project note owns itself; anything beneath a
// project's folder belongs to it.
func projectOwner(h index.Hit) string {
	if h.Kind == "project" {
		return h.Slug
	}
	rest, ok := strings.CutPrefix(h.Slug, "projects/")
	if !ok {
		return ""
	}
	if i := strings.Index(rest, "/"); i >= 0 {
		return "projects/" + rest[:i]
	}
	return "projects/" + rest
}

func withoutOwnSections(hits []index.Hit) []index.Hit {
	out := hits[:0]
	for _, h := range hits {
		if strings.HasPrefix(h.Slug, session.CheckpointDir+"/") || h.Kind == "memory" {
			continue
		}
		out = append(out, h)
	}
	return out
}

// scope is the name continuity is filed under.
//
// It is the project's trailing segment ("kestrel-one"), not its full slug
// ("projects/kestrel-one"), because that is the name an agent passes to
// checkpoint and the name edges resolve against. Filing work under the folder
// path would mean a checkpoint written before the project note existed could
// never be found after it did.
func (p Pack) scope() string {
	if p.Project != nil {
		slug := p.Project.Slug
		if i := strings.LastIndex(slug, "/"); i >= 0 {
			return slug[i+1:]
		}
		return slug
	}
	return strings.TrimSpace(p.Hint)
}

// Continuity is the scope this pack's sessions and checkpoints are filed under:
// the project, narrowed to the worktree when the agent is standing in a linked
// one. Exported because a caller that wants to write into the same session — a
// note saying it resumed, say — has to key it the way the pack read it.
//
// A path segment rather than a joined name, because that is what it becomes in
// the vault: sessions/kestrel/feature-x/, a folder inside the project's rather
// than a sibling of it. A worktree is not another project — it is the same
// repository with a second working tree — and the layout should not claim
// otherwise. It also means a main checkout is untouched by any of this: its
// history is the files directly inside sessions/kestrel/, and a listing that
// skips directories cannot see the worktrees at all.
func (p Pack) Continuity() string {
	base := p.scope()
	w := strings.TrimSpace(p.Worktree)
	if base == "" || w == "" {
		return base
	}
	return base + "/" + w
}

// graphReach pulls in notes one hop from the project that retrieval did not
// already find.
//
// This is the case ranked retrieval structurally misses: a note that never
// mentions the query's words but that the project explicitly depends on. On the
// demo vault, asking about the bill of materials would not surface the yield
// note, even though the yield is what the cost hinges on — the vault says so in
// an edge, and an edge is a fact the user asserted.
func (p Pack) graphReach(db *sql.DB) []index.Hit {
	if p.Project == nil {
		return nil
	}
	g, err := graph.Ego(db, p.Project.Slug, 1, false)
	if err != nil {
		return nil
	}
	have := map[string]bool{p.Project.Slug: true}
	for _, h := range p.Notes {
		have[h.Slug] = true
	}

	ix := &index.Index{DB: db}
	var out []index.Hit
	for _, n := range g.Nodes {
		if n.Hops == 0 || have[n.Slug] {
			continue
		}
		// Checkpoints arrive through their own section; pulling them in here
		// would print the same work twice.
		if n.Kind == "checkpoint" {
			continue
		}
		h, ok := ix.HitBySlug(n.Slug)
		if !ok {
			continue
		}
		h.Via = p.Project.Slug
		out = append(out, h)
		have[n.Slug] = true
	}
	// Deterministic order; the budget decides how many survive.
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out
}

// certainDirect is how many top-ranked search hits are placed ahead of the
// graph's contribution.
const certainDirect = 3

// interleave decides the order the budget will consume notes in, and therefore
// which notes actually reach the agent.
//
// Appending graph hits after the direct ones seems natural and is wrong: they
// end up last in the queue, the budget runs out on the eighth semantic match,
// and the one note ranked retrieval structurally could not find is the one that
// gets dropped. That is the exact failure this feature exists to prevent.
//
// So the top few direct hits go first — those are certainly relevant — and then
// the graph's notes, ahead of the long tail of weaker matches. A note the user
// explicitly linked to this project outranks the eighth-best guess about what
// they meant.
func interleave(direct, viaGraph []index.Hit) []index.Hit {
	if len(viaGraph) == 0 {
		return direct
	}
	head := direct
	var tail []index.Hit
	if len(direct) > certainDirect {
		head, tail = direct[:certainDirect], direct[certainDirect:]
	}
	out := make([]index.Hit, 0, len(direct)+len(viaGraph))
	out = append(out, head...)
	out = append(out, viaGraph...)
	return append(out, tail...)
}

// openLoops returns commitments still outstanding, those touching this project
// first. An agent picking up work should know what was promised before it
// decides what to do next.
func openLoops(db *sql.DB, p *project.Project) []secretary.Commitment {
	loops, err := secretary.Open_(db)
	if err != nil {
		return nil
	}
	if p == nil {
		return loops
	}
	terms := append([]string{p.Name, p.Slug}, p.Aliases...)
	var mine, rest []secretary.Commitment
	for _, c := range loops {
		if mentionsAny(c.Text, terms) {
			mine = append(mine, c)
		} else {
			rest = append(rest, c)
		}
	}
	return append(mine, rest...)
}

func mentionsAny(text string, terms []string) bool {
	lower := strings.ToLower(text)
	for _, t := range terms {
		t = strings.ToLower(strings.TrimSpace(t))
		if t != "" && strings.Contains(lower, t) {
			return true
		}
	}
	return false
}

// resolve maps a request to a project: the explicit hint first, then a file the
// project has touched, then the file's parent directory, and finally the task
// text itself — an agent that says "continue the MCP server work" has named its
// project without knowing it.
func resolve(db *sql.DB, req Request) *project.Project {
	if h := strings.TrimSpace(req.Hint); h != "" {
		if p, ok, err := project.Get(db, h); err == nil && ok {
			return &p
		}
	}

	projects, err := project.Detect(db)
	if err != nil {
		return nil // no project layer available: degrade gracefully
	}

	if h := strings.TrimSpace(req.Hint); h != "" {
		base := strings.ToLower(filepath.Base(h))
		for _, p := range projects { // most-recently-active first
			for _, f := range p.Files {
				if strings.EqualFold(f.Path, h) || strings.ToLower(filepath.Base(f.Path)) == base {
					pp := p
					return &pp
				}
			}
		}
		if dir := filepath.Base(filepath.Dir(h)); dir != "" && dir != "." && dir != string(filepath.Separator) {
			if p, ok, err := project.Get(db, dir); err == nil && ok {
				return &p
			}
		}
	}

	if task := strings.TrimSpace(req.Task); task != "" {
		for _, p := range projects {
			if mentionsAny(task, append([]string{p.Name, p.Slug}, p.Aliases...)) {
				pp := p
				return &pp
			}
		}
	}
	return nil
}

// Carried is a one-line inventory of what this pack actually contains: the
// receipt a host shows the user so a restore is something they can see happen
// rather than something they have to take on faith.
//
// It counts and never characterises. "4 memories" is checkable against the
// text below it; "the important context" is not, and the moment a receipt says
// something the body does not support, every later receipt is worth less.
//
// Empty when the pack carries nothing, so a caller can tell "restored nothing"
// from "restored things I did not enumerate" and say the honest one.
func (p Pack) Carried() string {
	var parts []string
	add := func(n int, one, many string) {
		if n <= 0 {
			return
		}
		if n == 1 {
			parts = append(parts, "1 "+one)
			return
		}
		parts = append(parts, itoa(n)+" "+many)
	}
	if p.Checkpoint != nil {
		parts = append(parts, "the last checkpoint")
	}
	add(len(p.Working), "uncommitted note", "uncommitted notes")
	add(len(p.Notes), "note", "notes")
	add(len(p.Preferences)+len(p.Related), "memory", "memories")
	add(len(p.OpenLoops), "open loop", "open loops")
	// Worth naming separately: a superseded value that was *kept out* is the
	// single most distinctive thing this system does, and it is invisible in
	// the body precisely because it was excluded.
	add(len(p.Superseded), "stale value held back", "stale values held back")
	if len(parts) == 0 {
		return ""
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

func itoa(n int) string { return strconv.Itoa(n) }

// sameRepository keeps the checkpoints written in the repository at dir, and
// names the repository the newest one came from when that one is dropped.
//
// A project is a folder name, and two unrelated repositories called "api"
// share it. Handing one's stopping place to the other tells an agent to carry
// on work that belongs to someone else. Remotes are compared when both sides
// have one and paths otherwise; with neither, or a checkpoint from before this
// was recorded, there is nothing to tell them apart and it is kept.
func sameRepository(all []session.Checkpoint, dir string) ([]session.Checkpoint, string) {
	remote, root := gitstate.Identity(dir)
	var kept []session.Checkpoint
	other := ""
	for i, c := range all {
		differs := false
		switch {
		case remote != "" && c.Git.Remote != "":
			differs = remote != c.Git.Remote
		case root != "" && c.Git.Root != "":
			// A checkpoint written before roots were spelled as the disk
			// spells them may carry the case its shell was typed in. Read
			// back only when the strings differ: the disk is touched for a
			// mismatch, not for every checkpoint.
			differs = root != c.Git.Root && root != scope.OnDisk(c.Git.Root)
		}
		if !differs {
			kept = append(kept, c)
			continue
		}
		if i == 0 {
			other = c.Git.Remote
			if other == "" {
				other = c.Git.Root
			}
		}
	}
	return kept, other
}

// noteDrift records where the tree stands when that is not where the
// checkpoint left it. Only a differing commit counts: the same commit on a
// branch renamed underneath it is not a handoff hazard, and a tree that has
// simply gained uncommitted work since is the ordinary case.
func (p *Pack) noteDrift(dir string) {
	if dir == "" || p.Checkpoint == nil || p.Checkpoint.Git.Commit == "" {
		return
	}
	branch, commit := gitstate.Head(dir)
	if commit == "" || commit == p.Checkpoint.Git.Commit {
		return
	}
	p.Drifted = &gitstate.State{Branch: branch, Commit: commit}
}

// markRulings measures each handed-over dead end against the commit its
// checkpoint recorded. Newest first, so a ruling restated in a later
// checkpoint is measured from the later commit — the one it was last
// confirmed at.
//
// A ruling a person re-confirmed with `logos review --stale` is measured from
// the commit they confirmed it at instead: they looked at the files that moved
// and said it still holds, and warning again about the same commits would
// teach them the warning means nothing.
func (p *Pack) markRulings(dir string, reviews map[string]session.Review) {
	if p.Checkpoint == nil {
		return
	}
	a := gitstate.NewAnchors(dir)
	if a == nil {
		return
	}
	// Seen before it is measured: once the newest copy of a ruling shows no
	// drift, an older copy measured from an older commit must not warn about
	// changes the newer one was recorded on top of.
	seen := map[string]bool{}
	cps := append([]session.Checkpoint{*p.Checkpoint}, p.History...)
	for _, c := range cps {
		for _, f := range c.Failed {
			k := normalizeKey(f)
			if seen[k] {
				continue
			}
			seen[k] = true
			p.measureRuling(a, f, c.TS, c.Git.Commit, reviews)
		}
	}
}

// sourceRulings records in RulingSources where in its transcript each handed
// over dead end came from, for the checkpoints that recorded a turn count.
//
// The span starts after the previous checkpoint of the same conversation, which
// the few checkpoints the pack carries may not include, so the whole history is
// read when any of them has a count — and only then, so a vault with none pays
// nothing.
func (p *Pack) sourceRulings(vault string) {
	if p.Checkpoint == nil || vault == "" {
		return
	}
	cps := append([]session.Checkpoint{*p.Checkpoint}, p.History...)
	counted := false
	for _, c := range cps {
		counted = counted || (c.Turns > 0 && c.HostSession != "")
	}
	if !counted {
		return
	}
	// One conversation's folder per host session, not the project's whole
	// history: a pointer needs one predecessor.
	convos := map[string][]session.Checkpoint{}
	for _, c := range cps {
		ptr := ""
		if c.HostSession != "" {
			if _, ok := convos[c.HostSession]; !ok {
				convos[c.HostSession] = session.ConversationCheckpoints(vault, c.HostSession)
			}
			ptr = session.SourcePointer(c, convos[c.HostSession])
		}
		if ptr == "" {
			continue
		}
		for _, f := range c.Failed {
			k := normalizeKey(f)
			if _, dup := p.RulingSources[k]; dup {
				continue
			}
			if p.RulingSources == nil {
				p.RulingSources = map[string]string{}
			}
			p.RulingSources[k] = ptr
		}
	}
}

// measureRuling records in RulingDrift whether the files ruling f names have
// changed since the commit it was recorded on, or last reviewed at.
func (p *Pack) measureRuling(a *gitstate.Anchors, f string, ts int64, recorded string, reviews map[string]session.Review) {
	k := normalizeKey(f)
	_, commit := reviews[k].For(ts, recorded)
	// Measured the way before_you_try and `logos review --stale` measure it,
	// structured anchor included, so every warning here is one --stale offers
	// to settle.
	rec := deadend.ParseRecord(textmatch.Flatten(f))
	d, ok := a.SinceAnchor(commit, rec.Anchor, rec.Raw)
	if !ok {
		return
	}
	if p.RulingDrift == nil {
		p.RulingDrift = map[string]*gitstate.Drift{}
	}
	p.RulingDrift[k] = &d
}

// hasWork is whether any of these checkpoints is more than updates.
func hasWork(cps []session.Checkpoint) bool {
	return slices.ContainsFunc(cps, func(c session.Checkpoint) bool { return !c.OnlyUpdates() })
}

// stoppedAt picks the checkpoint work resumes from out of a project's newest,
// and the few before it. One that only answers for earlier entries is not
// where anything stopped: it goes with the history, so the decisions it
// replaced are still read, and does not use up one of history's few places.
func stoppedAt(all []session.Checkpoint) (*session.Checkpoint, []session.Checkpoint) {
	at := max(slices.IndexFunc(all, func(c session.Checkpoint) bool { return !c.OnlyUpdates() }), 0)
	var hist []session.Checkpoint
	for i, n := 0, 1; i < len(all) && n < checkpointDepth; i++ {
		if i == at {
			continue
		}
		hist = append(hist, all[i])
		if !all[i].OnlyUpdates() {
			n++
		}
	}
	return &all[at], hist
}

// applyUpdates leaves out the entries a later session replaced or closed, the
// way applyReviews leaves out the ones a person retired, and keeps where the
// rest stand for the render to mark the disputed ones.
func (p *Pack) applyUpdates(db *sql.DB, vaultDir string) {
	if p.Checkpoint == nil {
		return
	}
	st, err := entries.Standings(db, vaultDir, p.historyScope)
	if err != nil {
		p.SettledErr = err
		return
	}
	p.standings = st
	left := map[*session.Standing]bool{}
	prune := func(c session.Checkpoint) session.Checkpoint {
		c, out := st.Prune(c)
		for _, s := range out {
			left[s] = true
		}
		return c
	}
	cp := prune(*p.Checkpoint)
	p.Checkpoint = &cp
	hist := make([]session.Checkpoint, 0, len(p.History))
	for _, c := range p.History {
		hist = append(hist, prune(c))
	}
	p.History = hist
	p.Settled = len(left)
}

// disputed is the warning after an entry two sessions disagree about, "" for
// one that simply stands.
func (p *Pack) disputed(kind session.EntryKind, text string) string {
	if n := p.standings.Note(p.standings.Of(session.RefOf(kind, text))); n != "" {
		return " — ⚠ " + n
	}
	return ""
}

// withDisputes is a list as the render prints it, disputes marked.
func (p *Pack) withDisputes(kind session.EntryKind, items []string) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it+p.disputed(kind, it))
	}
	return out
}

// applyReviews drops the rulings a person retired with `logos review --stale`
// from every checkpoint the pack hands over. The checkpoints on disk keep them
// — a checkpoint is what was said at the time — but a ruling someone looked at
// and called obsolete is no longer something the next agent should avoid.
// Copies, so the checkpoint value the caller passed in is not edited.
func (p *Pack) applyReviews(reviews map[string]session.Review) {
	if len(reviews) == 0 || p.Checkpoint == nil {
		return
	}
	left, kept := map[string]bool{}, map[string]bool{}
	keep := func(c *session.Checkpoint) {
		var out []string
		for _, f := range c.Failed {
			k := session.ReviewKey(f)
			if retired, _ := reviews[k].For(c.TS, c.Git.Commit); retired {
				left[k] = true
				continue
			}
			kept[k] = true
			out = append(out, f)
		}
		c.Failed = out
	}
	cp := *p.Checkpoint
	keep(&cp)
	p.Checkpoint = &cp
	hist := make([]session.Checkpoint, len(p.History))
	copy(hist, p.History)
	for i := range hist {
		keep(&hist[i])
	}
	p.History = hist
	// A ruling recorded again after it was retired is still handed over, from
	// the later checkpoint, so it is not one that was left out.
	for k := range left {
		if !kept[k] {
			p.Retired++
		}
	}
}

// IntentFrom names the earlier checkpoint a reason was inherited from, so the
// render can say whose reason it is and how old.
type IntentFrom struct {
	Agent string `json:"agent,omitempty"`
	TS    int64  `json:"ts"`
}

func (p *Pack) resolveIntent(vault, scope string) {
	earlier := p.History
	if strings.TrimSpace(p.Checkpoint.Intent) == "" {
		if p.Inherited {
			scope = p.scope()
		}
		// Only when the latest checkpoint does not state it: the deeper read
		// is the price of a long task, not of every resume.
		if deep, err := session.History(vault, scope, session.IntentDepth); err == nil {
			for i := range deep {
				if deep[i].Session == p.Checkpoint.Session {
					earlier = deep[i+1:]
					break
				}
			}
		}
	}
	why, from := session.IntentFor(*p.Checkpoint, earlier)
	p.Intent = why
	if from != nil {
		p.IntentFrom = &IntentFrom{Agent: from.Agent, TS: from.TS}
	}
}

// loadPromoted fills Promoted and takes those memories out of Related, so a
// promoted decision is said once, where the decisions are.
func (p *Pack) loadPromoted(db *sql.DB, vaultDir string) {
	if p.scope() == "" {
		return
	}
	mems, err := memory.AllInProject(db, p.scope())
	if err != nil {
		p.PromotedErr = err
		return
	}
	ids, texts := map[int64]bool{}, map[string]bool{}
	for _, m := range mems {
		if m.Source == memory.SourceCheckpoints && (m.Project == p.scope() || m.Project == p.Continuity()) {
			ids[m.ID] = true
			// Still taken out of the lists below: a decision a later session
			// replaced is no more current as a memory than as a checkpoint line.
			if !p.standings.Retired(session.KindDecision, m.Text) {
				p.Promoted = append(p.Promoted, m)
			}
			texts[strings.TrimSpace(m.Text)] = true
		}
	}
	if len(ids) == 0 {
		return
	}
	related := p.Related[:0:0]
	for _, m := range p.Related {
		if !ids[m.ID] {
			related = append(related, m)
		}
	}
	p.Related = related
	// The project profile reads every context memory as a goal, so a promoted
	// decision was printed there twice more: once as a goal, once as known.
	if pr := p.Project; pr != nil {
		kept := pr.Memories[:0:0]
		for _, m := range pr.Memories {
			if !ids[m.ID] {
				kept = append(kept, m)
			}
		}
		pr.Memories = kept
		goals := pr.Goals[:0:0]
		for _, g := range pr.Goals {
			if !texts[strings.TrimSpace(g)] {
				goals = append(goals, g)
			}
		}
		pr.Goals = goals
	}
	// Counted over the window promotion reads, not the few checkpoints the
	// pack does: a decision is promoted precisely because it outlived those.
	// Against the memory's own project, which is the one PromoteDecisions
	// counted it in, whatever continuity this pack fell back to.
	p.PromotedFrom = map[int64]int{}
	hist := map[string][]session.Checkpoint{}
	for _, m := range p.Promoted {
		all, ok := hist[m.Project]
		if !ok {
			if all, err = session.History(vaultDir, m.Project, session.DecisionWindow); err != nil {
				p.PromotedErr = err
			}
			hist[m.Project] = all
		}
		k := session.DecisionKey(m.Text)
		for _, c := range all {
			for _, d := range c.Decisions {
				if session.DecisionKey(d) == k {
					p.PromotedFrom[m.ID]++
					break
				}
			}
		}
	}
}
