// Package deadend answers one question: has this been tried before?
//
// Every other retrieval path here is pull — an agent asks, and the store
// answers. This one is push. The agent is about to propose something, and the
// useful move is to interrupt: *you tried that in March, here is why it did not
// work, here is who found out.*
//
// The distinction matters more than it looks. `resume` gives an arriving agent
// the last checkpoint, which covers the approach ruled out yesterday on the
// project it is already working on. It does nothing for the approach ruled out
// in March, on a project nobody mentioned, by an agent that no longer exists.
// That knowledge is in the vault — it just has no way of reaching the moment it
// would have been useful, because nobody thinks to search for the thing they
// are about to suggest.
//
// So the corpus is every dead end recorded anywhere in the vault, and the query
// is the proposal itself. This is also the part of the system that cannot be
// copied: the mechanism is a morning's work, and the two years of accumulated
// "we tried that" is not.
//
// # What counts as a dead end
//
// Checkpoints carry a Failed list, which is the curated corpus — someone chose
// to write those down as ruled out. Working notes are messier and matter
// anyway: an agent killed before it could check in leaves its findings only
// there, and "the audio team vetoed dropping the second mic" is exactly the
// kind of thing that dies with the session. Those are admitted when they read
// as a failure, by an explicit marker rather than by sentiment, because a note
// wrongly filed as a dead end will stop work that should have happened.
package deadend

import (
	"database/sql"
	"errors"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Coder8124/logos/internal/gitstate"
	"github.com/Coder8124/logos/internal/provider"
	"github.com/Coder8124/logos/internal/session"
	"github.com/Coder8124/logos/internal/textmatch"
)

// Source says where a ruling came from, which is also how much to trust it.
type Source string

const (
	// FromCheckpoint is a Failed entry someone deliberately recorded.
	FromCheckpoint Source = "checkpoint"
	// FromNote is a working note that reads as a failure. Never committed, so
	// it may be a first impression rather than a conclusion.
	FromNote Source = "working note"
)

// A Ruling is something already tried that did not work.
type Ruling struct {
	Text    string  `json:"text"`
	Project string  `json:"project"`
	Agent   string  `json:"agent"`
	When    int64   `json:"when"`
	Slug    string  `json:"slug,omitempty"`
	Source  Source  `json:"source"`
	Score   float64 `json:"score"`
	// Elsewhere is true when this was ruled out on a different project than the
	// one being asked about. Still worth saying, and worth flagging: what failed
	// on other hardware may not fail here, and presenting it as settled would be
	// the same overreach this package exists to prevent.
	Elsewhere bool `json:"elsewhere"`
	// Record is Text, typed — Layer: unclassified and a Route equal to Text
	// itself for every ruling recorded before this schema existed. Kept
	// alongside Text rather than replacing it so nothing here has to branch on
	// which kind of entry it got.
	Record Record `json:"record"`
	// Stale marks a version-bound ruling old enough that the dependency it
	// names may have moved since — see PossiblySuperseded. Never grounds for
	// dropping the ruling, only for saying so.
	Stale bool `json:"stale,omitempty"`
	// Commit is the repository's HEAD when the checkpoint holding this was
	// written. Empty for a working note, which records no repository.
	Commit string `json:"commit,omitempty"`
	// Drift is set when the files this ruling names have changed since
	// Commit — see MarkDrift. Like Stale, a reason to say so, never to drop it.
	Drift *gitstate.Drift `json:"drift,omitempty"`
	// Method is which arm of Matches caught this: the same words, the same
	// idea, or both. A match is a claim, and how it was made is part of how
	// far to trust it.
	Method string `json:"method,omitempty"`
	// Transcript says which transcript turns the ruling came from, when its
	// checkpoint recorded them. Rendered from frontmatter at read time and
	// never stored in a note or body: Collect re-reads those, and a pointer
	// written there would come back as a new ruling.
	Transcript string `json:"transcript,omitempty"`
}

// The values of Ruling.Method.
const (
	MatchedLexically    = "lexical"
	MatchedSemantically = "semantic"
	MatchedBoth         = "lexical and semantic"
)

// ErrNoLocalModel is CheckNoting's semanticErr when no embedder is
// configured. Only a local runtime is ever asked (nothing leaves the
// machine), so with none the check is lexical — and a paraphrase of a ruled-
// out approach passes it unseen, which the caller has to be able to say.
var ErrNoLocalModel = errors.New("no local embedding model is in use")

// MarkDrift notes, on each ruling, whether the files it names have changed in
// the repository at dir since it was recorded. Only the rulings about to be
// shown are measured: it costs a git call per named file.
func MarkDrift(hits []Ruling, dir string) {
	a := gitstate.NewAnchors(dir)
	if a == nil {
		return
	}
	for i := range hits {
		// SinceAnchor falls back to Since unchanged when Record.Anchor is
		// empty or fails to parse — every ruling recorded before this field
		// existed, and a hand-edited one, are measured exactly as before.
		if d, ok := a.SinceAnchor(hits[i].Commit, hits[i].Record.Anchor, hits[i].Record.Raw); ok {
			hits[i].Drift = &d
		}
	}
}

// failureMarkers are how people write down that something did not work.
//
// Explicit markers rather than a sentiment judgement. The cost of a miss is
// that an agent rediscovers a dead end; the cost of a false positive is that it
// abandons a live approach because a note sounded negative. Those are not
// symmetric, so this list only matches people saying it outright.
var failureMarkers = []string{
	"didn't work", "did not work", "doesn't work", "does not work",
	"won't work", "will not work", "failed", "fails ", "fails.", "failing",
	"vetoed", "rejected", "ruled out", "dead end", "no movement",
	"not viable", "unworkable", "gave up", "abandoned", "backed out",
	"blocked by", "no good", "not possible", "cannot", "can't ",
	// The outcome that made someone stop, not the verdict they filed afterward.
	// These are the common phrasings a checkpoint's Failed list never sees
	// because the agent wrote them into a note and was gone before it could
	// promote them. Each one is a conclusion on its own — "slow" is a status,
	// "too slow" is a decision — so widening here does not cost precision.
	"too slow", "too expensive", "too costly", "not worth it",
	"reverted", "rolled back", "made it worse", "made things worse",
	"dead-end", "gave up on",
}

func readsAsFailure(s string) bool {
	low := strings.ToLower(s)
	for _, m := range failureMarkers {
		if strings.Contains(low, m) {
			return true
		}
	}
	return false
}

// depth is how many checkpoints back to read per project: all of them. Dead
// ends do not expire — the whole point is reaching work old enough that nobody
// remembers it. It was 50, and a project a few months old went blind to its
// own oldest rulings, the ones this package exists for (#185). Reading every
// checkpoint is a directory of small markdown files, milliseconds per hundred.
const depth = 0

// settledIn answers whether a later session's updates closed or replaced a
// project's dead end, reading each project's checkpoints once and only when
// asked. A project that cannot be read has none settled: its rulings are then
// handed over as recorded, and a warning too many costs less than one too few.
func settledIn(vaultDir string) func(project, text string) bool {
	read := map[string]session.Standings{}
	return func(project, text string) bool {
		base, _, _ := strings.Cut(project, "/")
		st, ok := read[base]
		if !ok {
			st, _ = session.ReadStandings(vaultDir, base, nil)
			read[base] = st
		}
		return st.Retired(session.KindDeadEnd, text)
	}
}

// Collect gathers every recorded dead end. An empty project means the whole
// vault, which is the interesting case: the approach that failed on one project
// is often the same approach about to be proposed on another.
func Collect(vaultDir string, db *sql.DB, project string) ([]Ruling, error) {
	projects := []string{project}
	if strings.TrimSpace(project) == "" {
		var err error
		// Scopes, not Projects: a ruling recorded from a git worktree is
		// nested one level down, and this package exists to surface exactly
		// the approach somebody already paid to rule out.
		if projects, err = session.Scopes(vaultDir); err != nil {
			return nil, err
		}
	}

	var out []Ruling
	settled := settledIn(vaultDir)
	for _, proj := range projects {
		history, err := session.History(vaultDir, proj, depth)
		if err != nil {
			continue // one unreadable project must not hide the others
		}
		// What `logos review --stale` decided: a retired ruling is not a dead
		// end any more, and a re-confirmed one is measured from the commit it
		// was confirmed at. An unreadable file leaves the rulings as recorded.
		reviews, _ := session.Reviews(vaultDir, proj)
		for _, c := range history {
			pointer := session.SourcePointer(c, history)
			for _, f := range c.Failed {
				// Checkpoints written before checkpoint dropped placeholders
				// still carry "none this session" on disk.
				if !session.IsDeadEnd(f) {
					continue
				}
				retired, commit := reviews[session.ReviewKey(f)].For(c.TS, c.Git.Commit)
				if retired || settled(proj, f) {
					continue
				}
				rec := ParseRecord(textmatch.Flatten(f))
				out = append(out, Ruling{
					Text: rec.Route, Project: proj, Agent: c.Agent,
					When: c.TS, Slug: c.Slug, Source: FromCheckpoint, Commit: commit,
					Record: rec, Stale: PossiblySuperseded(rec.Scope, c.TS, time.Now()),
					Transcript: pointer,
				})
			}
		}

		if db == nil {
			continue
		}
		notes, err := session.Uncommitted(db, proj)
		if err != nil {
			continue
		}
		for _, n := range notes {
			// A note written in the typed record shape is a dead end whether or
			// not it happens to contain one of the markers above. The markers
			// exist to recognise a ruling someone wrote as ordinary prose; a
			// note anchored on `route:` was filed as a ruling on purpose — by
			// `logos tried --ruled-out`, which is the one way to record one
			// without waiting for a checkpoint — and second-guessing its
			// wording would lose exactly the entries that were deliberate.
			if readsAsFailure(n.Text) || ParseRecord(textmatch.Flatten(n.Text)).Typed() {
				rec := ParseRecord(textmatch.Flatten(n.Text))
				out = append(out, Ruling{
					Text: rec.Route, Project: proj, Agent: n.Agent,
					When: n.TS, Source: FromNote,
					Record: rec, Stale: PossiblySuperseded(rec.Scope, n.TS, time.Now()),
				})
			}
		}
	}
	return out, nil
}

// cosineFloor is when two phrasings of an approach count as the same approach.
//
// Higher than a retrieval threshold would be. Retrieval that surfaces a
// marginal note costs a glance; an interruption that fires on a marginal match
// costs credibility, and a checker an agent learns to ignore is worse than no
// checker — it is the same knowledge, now with a reason not to look.
const cosineFloor = 0.74

// Either arm at its own floor is a guess the other can overrule. Measured under
// nomic-embed-text, a proposal that shares only a project's vocabulary with a
// ruling reaches the floor on vocabulary alone (0.746 for a pre-commit check
// against a mistyped --no-verify), and two common words make half of a short
// ruling (a commit sha against a tag push, embedded at 0.611). Every true match
// measured had the other arm behind it, so at the floors each arm needs some
// of the other: a lexical match needs lexicalBacking, a semantic one
// semanticBacking. Only well above the floor does similarity stand alone,
// which keeps the cross-project case, the same idea in other words, found.
// The price is paid between the floors: a paraphrase at 0.74–0.80 sharing
// fewer than two words is no longer reported. None of the true pairs measured
// sat there, and a missed interruption costs less than a false one.
const (
	lexicalBacking  = 0.65
	semanticBacking = 0.25
	cosineAlone     = 0.80
)

// Matches is the rule both halves of before_you_try apply to a candidate:
// dead ends here, procedures in internal/procedure, so a proposal is not
// judged one way against what failed and another against what worked.
// embedded is whether semantic is a measurement at all. A ruling the embedder
// never reached, or one whose vector it cannot be compared with, has no
// second opinion to give, and lexical alone is what the check was before
// embeddings; it stays that.
func Matches(lexical, semantic float64, embedded bool) bool {
	return matchedBy(lexical, semantic, embedded) != ""
}

// matchedBy is Matches, naming the arm that passed, or "" for no match.
func matchedBy(lexical, semantic float64, embedded bool) string {
	byWords := lexical >= textmatch.Related && (!embedded || semantic >= lexicalBacking)
	byMeaning := semantic >= cosineAlone || (semantic >= cosineFloor && lexical >= semanticBacking)
	switch {
	case byWords && byMeaning:
		return MatchedBoth
	case byWords:
		return MatchedLexically
	case byMeaning:
		return MatchedSemantically
	}
	return ""
}

// Check returns the recorded dead ends bearing on a proposed approach, best
// match first.
//
// Two ways to match, each needing a little of the other near its floor (see
// cosineAlone). Lexical containment catches a proposal
// restating the original almost word for word, which is the common case when an
// agent has read the project note and is working from the same vocabulary.
// Embedding similarity catches the opposite case — the same idea in different
// words — and is what makes this useful across projects, where the vocabulary
// has no reason to line up. With no embedder available the lexical arm still
// works, so this degrades rather than disappearing.
func Check(vaultDir string, db *sql.DB, p *provider.Provider, embedModel, proposed, project string, k int) ([]Ruling, error) {
	hits, _, err := CheckNoting(vaultDir, db, p, embedModel, proposed, project, k)
	return hits, err
}

// CheckNoting is Check, also returning why the semantic arm did not cover the
// whole corpus, if it did not. Degrading to lexical is fine; doing it silently
// made a weaker check read exactly like a full one that found nothing.
func CheckNoting(vaultDir string, db *sql.DB, p *provider.Provider, embedModel, proposed, project string, k int) (hits []Ruling, semanticErr error, err error) {
	if strings.TrimSpace(proposed) == "" {
		return nil, nil, nil
	}
	corpus, err := Collect(vaultDir, db, "")
	if err != nil {
		return nil, nil, err
	}
	if len(corpus) == 0 {
		return nil, nil, nil
	}

	asked := textmatch.Subject(proposed)
	lexical := make([]float64, len(corpus))
	for i, r := range corpus {
		subject := textmatch.Subject(r.Text)
		lexical[i] = textmatch.Overlap(asked, subject)
		// Half of a two-word ruling is a single word, and one shared word is
		// not the same approach: "session cookies" matched a proposal about
		// capturing session activity.
		if len(subject) >= 2 && sharedWords(asked, subject) < 2 {
			lexical[i] = 0
		}
	}

	semantic := make([]float64, len(corpus))
	embedded := make([]bool, len(corpus))
	if p == nil {
		semanticErr = ErrNoLocalModel
	} else {
		// Only the proposal is new on a typical call; the rulings come from the
		// cache and are embedded once, when they first appear.
		if query, err := p.Embed(embedModel, []string{proposed}); err != nil {
			semanticErr = err
		} else {
			texts := make([]string, len(corpus))
			for i, r := range corpus {
				texts[i] = r.Text
			}
			vecs, err := rulingVectors(db, p, embedModel, texts)
			semanticErr = err
			for i := range corpus {
				semantic[i], embedded[i] = Similarity(query[0], vecs[i])
			}
		}
	}

	for i, r := range corpus {
		r.Method = matchedBy(lexical[i], semantic[i], embedded[i])
		if r.Method == "" {
			continue
		}
		r.Score = math.Max(lexical[i], semantic[i])
		r.Elsewhere = project != "" && r.Project != project
		hits = append(hits, r)
	}

	sort.SliceStable(hits, func(a, b int) bool {
		// Same-project rulings lead: they are about this hardware, this
		// codebase, this constraint, and need no caveat to act on.
		if hits[a].Elsewhere != hits[b].Elsewhere {
			return !hits[a].Elsewhere
		}
		return hits[a].Score > hits[b].Score
	})
	if k > 0 && len(hits) > k {
		hits = hits[:k]
	}
	return hits, semanticErr, nil
}

func sharedWords(a, b map[string]bool) int {
	n := 0
	for w := range b {
		for v := range a {
			if textmatch.Akin(w, v) {
				n++
				break
			}
		}
	}
	return n
}

// Similarity is the cosine of two embeddings, and whether they could be
// compared at all. A pair of different sizes — the runtime changed under the
// same model name and the cache still holds the old vectors — has no score,
// and reporting it as zero made it a confident "unrelated".
func Similarity(a, b []float32) (float64, bool) {
	if len(a) == 0 || len(b) == 0 || len(a) != len(b) {
		return 0, false
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0, false
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb)), true
}
