package ops

import (
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Coder8124/logos/internal/deadend"
	"github.com/Coder8124/logos/internal/entries"
	"github.com/Coder8124/logos/internal/gitstate"
	"github.com/Coder8124/logos/internal/session"
	"github.com/Coder8124/logos/internal/textmatch"
	"github.com/Coder8124/logos/internal/untrusted"
	"github.com/Coder8124/logos/internal/vault"
)

// Ledger is what one WriteLedger pass wrote.
type Ledger struct {
	Path        string // vault-relative, slash-separated
	Checkpoints int    // how many it was derived from
	InForce     int    // decisions no later session replaced or closed
	Superseded  int    // decisions one did, struck through
	MayBeOld    int    // of those in force, the ones worded like a later one
	RuledOut    int    // dead ends still standing
	MayNotHold  int    // of those, the ones whose named files changed since
	Retired     int    // dead ends a person retired with `logos review --stale`
	Settled     int    // dead ends and questions replaced or closed since
	Questions   int    // open questions
	Problems    int    // problems nobody closed
	OnPage      int    // entries on the short page
	PageWords   int    // and the words they take
	LeftOff     int    // entries the page had no room for
	Worktrees   int    // linked worktree scopes read alongside the project's own
	Repaired    int    // list lines read without the tool-call tags they were saved with
	NotRuledOut int    // ruled-out entries left out because they say nothing was
	Old         int    // earlier entries waiting for the user in `logos review --old`
	// Measured is whether the dead ends were measured against a repository.
	// Without one "may no longer hold" was not asked, which is not the same
	// answer as "none changed".
	Measured bool
}

// WriteLedger writes a project's long-term history, derived from every
// checkpoint it has, to sessions/<project>/ledger.md, measuring each dead end
// against the repository at repoDir ("" for none).
//
// Checkpoints are short-term memory: resume reads a handful, and a decision
// or a dead end nobody restated falls out of every pack within a few dozen
// sessions however true it still is. The ledger ages by field instead of by
// position — a decision stays until a session replaces or closes it, a dead end stays
// until the files it names change, and then it is flagged rather than dropped,
// because a change to the file is evidence the cause moved, not proof.
//
// A view, never a record. Nothing here edits or removes a checkpoint, no
// table backs it, and it is rebuilt whole every time from markdown alone (the
// checkpoints, and reviewed.md for the rulings a person retired), so deleting
// it loses nothing. No model either: everything in it is a checkpoint's own
// structured field, quoted and cited, and what it adds around them says what
// was recorded and when — history, not a rulebook.
//
// accepted is the decisions the user accepted into memory (entries.Accepted),
// which no session's update takes out of force.
func WriteLedger(vaultDir, project, repoDir string, accepted map[string]bool) (Ledger, error) {
	scope := session.HistoryScope(vaultDir, project)
	if scope == "" {
		return Ledger{}, fmt.Errorf("project name %q has no letters or digits to find its checkpoints by", project)
	}
	names, err := session.WithWorktrees(vaultDir, project)
	if err != nil {
		return Ledger{}, fmt.Errorf("listing %s's worktree checkpoints: %w", scope, err)
	}
	var scopes []scoped
	total := 0
	for _, s := range names {
		hist, err := session.History(vaultDir, s, 0)
		if err != nil {
			return Ledger{}, fmt.Errorf("reading %s's checkpoints: %w", s, err)
		}
		if len(hist) == 0 {
			continue
		}
		reviews, err := session.Reviews(vaultDir, s)
		if err != nil {
			// Not skipped: without it a ruling a person retired would come
			// back as standing, which is the review undone without saying so.
			return Ledger{}, fmt.Errorf("reading %s's review verdicts: %w", s, err)
		}
		scopes = append(scopes, scoped{name: s, hist: hist, reviews: reviews})
		total += len(hist)
	}
	if total == 0 {
		// Not an empty ledger: a file saying "nothing was decided" about a
		// project whose name was mistyped is a wrong answer, not no answer.
		return Ledger{}, fmt.Errorf("no checkpoints for %q, so there is no history to derive a ledger from", scope)
	}
	st, err := session.ReadStandings(vaultDir, project, accepted)
	if err != nil {
		return Ledger{}, err
	}
	old := len(entries.Old(st, time.Now()))
	text, l := renderLedger(scope, scopes, st, gitstate.NewAnchors(repoDir))
	l.Old = old
	l.Path = path.Join(session.CheckpointDir, scope, session.LedgerFile)
	// No lock: the content is a function of the checkpoints, and the write is
	// an atomic rename, so two passes racing leave one whole ledger either way.
	if err := vault.WriteAtomic(filepath.Join(vaultDir, filepath.FromSlash(l.Path)), []byte(text)); err != nil {
		return Ledger{}, fmt.Errorf("writing %s: %w", l.Path, err)
	}
	return l, nil
}

// LedgerReceipt is the line `logos ledger` prints for what it wrote.
func LedgerReceipt(l Ledger) string {
	measured := fmt.Sprintf("%d may no longer hold", l.MayNotHold)
	if !l.Measured {
		measured = "not measured against the code: not run from the project's repository"
	}
	retired := ""
	if l.Retired > 0 {
		retired = fmt.Sprintf(", %d retired in review", l.Retired)
	}
	if l.Settled > 0 {
		retired += fmt.Sprintf(", %d replaced or closed since", l.Settled)
	}
	wts := ""
	if l.Worktrees > 0 {
		wts = fmt.Sprintf(" (read with %d linked %s)", l.Worktrees, plural(l.Worktrees, "worktree", "worktrees"))
	}
	cleaned := ""
	if l.Repaired > 0 {
		cleaned += fmt.Sprintf("; cleaned %d %s saved with tool-call tags", l.Repaired, plural(l.Repaired, "line", "lines"))
	}
	if l.NotRuledOut > 0 {
		cleaned += fmt.Sprintf("; skipped %d ruled-out %s saying nothing was ruled out", l.NotRuledOut, plural(l.NotRuledOut, "entry", "entries"))
	}
	if cleaned != "" {
		cleaned += " (checkpoint files not changed)"
	}
	maybe := ""
	if l.MayBeOld > 0 {
		maybe = fmt.Sprintf(" (%d in force may have been replaced)", l.MayBeOld)
	}
	waiting := ""
	if l.Old > 0 {
		waiting = fmt.Sprintf("\n%d earlier %s nobody has confirmed since, or sessions disagree on — keep or close them with `logos review --old`",
			l.Old, plural(l.Old, "entry", "entries"))
	}
	return fmt.Sprintf("ledger: %d %s in force, %d superseded%s, %d ruled out (%s)%s, %d open %s, %d %s — %s%s%s\n"+
		"short page at the top: %d %s in %d words, %d left off%s",
		l.InForce, plural(l.InForce, "decision", "decisions"), l.Superseded, maybe,
		l.RuledOut, measured, retired,
		l.Questions, plural(l.Questions, "question", "questions"),
		l.Problems, plural(l.Problems, "problem", "problems"), l.Path, wts, cleaned,
		l.OnPage, plural(l.OnPage, "entry", "entries"), l.PageWords, l.LeftOff, waiting)
}

// ruling is one dead end across every checkpoint that recorded it.
type ruling struct {
	text    string   // the newest wording
	slugs   []string // newest first
	retired bool     // every copy retired in review
	drift   *gitstate.Drift
}

// asked is one open question or problem across every checkpoint that listed it.
type asked struct {
	text  string
	slugs []string
}

// scoped is one checkpoint folder the ledger reads: the project's own, or a
// linked worktree's under it, with that folder's own review verdicts.
type scoped struct {
	name    string
	hist    []session.Checkpoint // newest first
	reviews map[string]session.Review
}

// renderLedger is the ledger's text, a function of its arguments only — no
// clock, no map order — so the same checkpoints rebuild it byte for byte.
// scopes is the project's own folder first, when it has checkpoints, then its
// worktrees in name order.
func renderLedger(scope string, scopes []scoped, st session.Standings, a *gitstate.Anchors) (string, Ledger) {
	// One history for the dead ends and questions, newest first across every
	// folder, each checkpoint ruled on by its own folder's review verdicts.
	var hist []session.Checkpoint
	reviewsOf := map[string]map[string]session.Review{}
	for _, sc := range scopes {
		hist = append(hist, sc.hist...)
		for _, c := range sc.hist {
			reviewsOf[c.Slug] = sc.reviews
		}
	}
	if len(scopes) > 1 {
		sort.SliceStable(hist, func(i, j int) bool {
			if hist[i].TS != hist[j].TS {
				return hist[i].TS > hist[j].TS
			}
			return hist[i].Slug > hist[j].Slug
		})
	}
	l := Ledger{Checkpoints: len(hist), Measured: a != nil}
	for _, c := range hist {
		l.Repaired += c.Repaired
		for _, f := range c.Failed {
			if !session.IsDeadEnd(f) {
				l.NotRuledOut++
			}
		}
	}
	var wts []string
	for _, sc := range scopes {
		if sc.name != scope {
			wts = append(wts, strings.TrimPrefix(sc.name, scope+"/"))
		}
	}
	l.Worktrees = len(wts)
	cite := citer(scope)
	var b strings.Builder

	// The span reads as a range, oldest to newest, so two dates side by side
	// are not taken for the only two checkpoints read.
	span := cite([]string{hist[0].Slug})
	if len(hist) > 1 {
		span = cite([]string{hist[len(hist)-1].Slug}) + " to " + span
	}
	fmt.Fprintf(&b, "---\ntype: ledger\nproject: %s\n---\n\n# Ledger: %s\n\n", scope, scope)
	from := ""
	if len(wts) > 0 {
		from = fmt.Sprintf(" (with linked %s %s)", plural(len(wts), "worktree", "worktrees"), quote(strings.Join(wts, ", ")))
	}
	fmt.Fprintf(&b, "_Derived by `logos ledger %s` from %d %s%s, %s. The checkpoints are the record: "+
		"this file is rebuilt from them whole, and deleting it loses nothing. Each entry quotes the checkpoints it cites._\n\n",
		scope, len(hist), plural(len(hist), "checkpoint", "checkpoints"), from, span)
	b.WriteString(untrusted.Boundary + "\n\n")
	head := b.String()
	b.Reset()
	// What the short page has to know that the standings do not say.
	gone, notes := map[session.EntryRef]bool{}, map[session.EntryRef]string{}

	// Decisions: grouped and matched exactly as PromoteDecisions groups and
	// supersedes them, over the same newest DecisionWindow checkpoints it
	// reads. The whole history gives a decision different first and last
	// times, and so a different verdict: a replacement once said long before
	// the window reads as a neighbour here and a reversal there. Only a
	// decision promote cannot see, one with no checkpoint in the window, is
	// judged on the whole history.
	//
	// Per folder, as promotion runs per folder: a worktree's decisions are
	// judged among its own checkpoints, so the ledger agrees with what each
	// pass promoted, and one already listed from an earlier folder is not
	// listed twice.
	var standing, struck []string
	listed := map[string]bool{}
	for _, sc := range scopes {
		s, x := decisionLines(sc.hist, st, cite, listed, notes)
		standing, struck = append(standing, s...), append(struck, x...)
	}
	l.InForce, l.Superseded, l.MayBeOld = len(standing), len(struck), len(notes)
	b.WriteString("## Decisions in force\n\n")
	b.WriteString("_Each as last worded. Struck through: a later checkpoint replaced or closed it by its ID. " +
		"Marked ⚠: a later decision is worded like it and may have replaced it, which only a session or you can say._\n\n")
	section(&b, append(standing, struck...))

	rulings, ruleOrder := rulingsIn(hist, reviewsOf, a)
	var live, retired, settled []string
	for _, k := range ruleOrder {
		r := rulings[k]
		ref := session.RefOf(session.KindDeadEnd, r.text)
		if r.retired {
			gone[ref] = true
			retired = append(retired, fmt.Sprintf("- ~~%s~~ — retired with `logos review --stale` — %s\n", deadEnd(r.text), cite(r.slugs)))
			continue
		}
		if s := st.Of(ref); s.Retired() {
			settled = append(settled, fmt.Sprintf("- ~~%s~~ — %s — %s\n", deadEnd(r.text), quote(st.Note(s)), cite(r.slugs)))
			continue
		}
		line := fmt.Sprintf("- %s — %s%s\n", deadEnd(r.text), cite(r.slugs), idTag(st, ref)) + disputeLine(st, session.KindDeadEnd, r.text)
		if r.drift != nil {
			notes[ref] = "files it names changed since, so it may no longer hold"
			line += "  - ⚠ " + quote(r.drift.Note()) + "\n"
			l.MayNotHold++
		}
		live = append(live, line)
	}
	l.RuledOut, l.Retired, l.Settled = len(live), len(retired), len(settled)
	b.WriteString("## Ruled out\n\n")
	if a != nil {
		b.WriteString("_Each stands until the files it names change; then it is flagged, not dropped._\n\n")
	} else {
		b.WriteString("_Not measured against the code: the ledger was not built from the project's repository._\n\n")
	}
	section(&b, append(append(live, retired...), settled...))

	open, answered := askedLines(hist, session.KindQuestion, st, cite)
	l.Questions = len(open)
	l.Settled += len(answered)
	b.WriteString("## Open questions\n\n")
	b.WriteString("_As asked. A later checkpoint that settled one without saying so leaves it listed._\n\n")
	section(&b, append(open, answered...))

	problems, fixed := askedLines(hist, session.KindProblem, st, cite)
	l.Problems = len(problems)
	l.Settled += len(fixed)
	b.WriteString("## Problems\n\n")
	b.WriteString("_As reported. A later checkpoint that fixed one without saying so leaves it listed._\n\n")
	section(&b, append(problems, fixed...))

	short, pg := renderPage(scope, hist, st, gone, notes)
	l.OnPage, l.PageWords, l.LeftOff = pg.shown, pg.words, pg.left
	whole := head + "## Short page\n\n" + short + "# Full history\n\n" + b.String()
	return strings.TrimRight(whole, "\n") + "\n", l
}

// idTag is the ID an entry has on the short page and in a checkpoint's
// updates, after the citation of its line in the history.
func idTag(st session.Standings, ref session.EntryRef) string {
	if s := st.Of(ref); s != nil {
		return " · " + s.ID
	}
	return ""
}

// askedLines is the open questions, or the problems, as ledger lines: those
// still open and those a later session replaced or closed.
func askedLines(hist []session.Checkpoint, kind session.EntryKind, st session.Standings, cite func([]string) string) (open, settled []string) {
	all, order := askedIn(hist, kind)
	for _, k := range order {
		q := all[k]
		ref := session.RefOf(kind, q.text)
		if s := st.Of(ref); s.Retired() {
			settled = append(settled, fmt.Sprintf("- ~~%s~~ — %s — %s\n", quote(q.text), quote(st.Note(s)), cite(q.slugs)))
			continue
		}
		open = append(open, fmt.Sprintf("- %s — %s%s\n", quote(q.text), cite(q.slugs), idTag(st, ref))+disputeLine(st, kind, q.text))
	}
	return open, settled
}

// disputeLine is the line under an entry two sessions disagree about.
func disputeLine(st session.Standings, kind session.EntryKind, text string) string {
	if n := st.Note(st.Of(session.RefOf(kind, text))); n != "" {
		return "  - ⚠ " + quote(n) + "\n"
	}
	return ""
}

// decisionLines is one folder's decisions as ledger lines, standing and
// struck, skipping and then marking those already listed.
//
// Only a session's own update strikes one. Wording alone used to, and of
// twelve such strikes checked by hand in this repository's history seven were
// wrong: two decisions about the same thing are worded alike whether or not
// one replaced the other. So likeness is a note, on the line and in notes.
func decisionLines(hist []session.Checkpoint, st session.Standings, cite func([]string) string, listed map[string]bool, notes map[session.EntryRef]string) (standing, struck []string) {
	_, order, byKey := heldIn(hist, st)
	winOrder, winKey, older := inWindow(hist, order, byKey)
	winBy, oldBy := supersessions(winOrder, winKey, st), supersessions(older, byKey, st)
	for _, k := range order {
		if listed[k] {
			continue
		}
		listed[k] = true
		h, by := byKey[k], winBy[k]
		ref := session.RefOf(session.KindDecision, h.text)
		if s := st.Of(ref); s.Retired() {
			struck = append(struck, fmt.Sprintf("- ~~%s~~ — %s — recorded in %s\n", quote(h.text), quote(st.Note(s)), cite(h.slugs)))
			continue
		}
		if winKey[k] == nil {
			by = oldBy[k]
		}
		line := fmt.Sprintf("- %s — %s%s\n", quote(h.text), cite(h.slugs), idTag(st, ref)) + disputeLine(st, session.KindDecision, h.text)
		if by != nil {
			// The later one is cited where it took the question up again, as
			// judged where it was judged — in the window or on the whole history.
			r := byKey[by.key]
			took := by.slugs[takenUp(byKeyFor(winKey, k, byKey), by)]
			line += fmt.Sprintf("  - ⚠ may have been replaced by %s (%s)\n", quote(r.text), cite([]string{took}))
			notes[ref] = "may have been replaced by "
			if s := st.Of(session.RefOf(session.KindDecision, r.text)); s != nil {
				notes[ref] += s.ID + ": "
			}
			notes[ref] += r.text
		}
		standing = append(standing, line)
	}
	return standing, struck
}

// byKeyFor is k's held as its supersession was judged: in the window when it
// has a checkpoint there, on the whole history otherwise.
func byKeyFor(winKey map[string]*held, k string, byKey map[string]*held) *held {
	if h := winKey[k]; h != nil {
		return h
	}
	return byKey[k]
}

// inWindow cuts the whole history's helds down to the newest DecisionWindow
// checkpoints, the ones promotion reads: winKey and winOrder are what heldIn
// over that window would give, and older lists the keys with no checkpoint in
// it. Derived from the one full pass rather than a second heldIn over the
// window, which read and keyed every windowed checkpoint's decisions twice.
func inWindow(hist []session.Checkpoint, order []string, byKey map[string]*held) (winOrder []string, winKey map[string]*held, older []string) {
	if len(hist) <= session.DecisionWindow {
		return order, byKey, nil
	}
	win := make(map[string]bool, session.DecisionWindow)
	for _, c := range hist[:session.DecisionWindow] {
		win[c.Slug] = true
	}
	winKey = map[string]*held{}
	for _, k := range order {
		h := byKey[k]
		n := 0 // slugs are newest first, so the window's are a prefix
		for n < len(h.slugs) && win[h.slugs[n]] {
			n++
		}
		if n == 0 {
			older = append(older, k)
			continue
		}
		w := *h
		w.slugs, w.when, w.conv = h.slugs[:n], h.when[:n], h.conv[:n]
		w.in = make(map[string]bool, n)
		for _, sl := range w.slugs {
			w.in[sl] = true
		}
		for _, sl := range h.confirmed {
			if win[sl] {
				w.in[sl] = true
			}
		}
		w.first = w.when[n-1]
		winKey[k] = &w
		winOrder = append(winOrder, k)
	}
	return winOrder, winKey, older
}

func section(b *strings.Builder, lines []string) {
	if len(lines) == 0 {
		b.WriteString("_None recorded._\n\n")
		return
	}
	for _, line := range lines {
		b.WriteString(line)
	}
	b.WriteString("\n")
}

// rulingsIn is every dead end in the history, keyed as resume and `logos
// review --stale` key them, in order of their newest appearance.
//
// Measured the way resume measures one (contextpack's markRulings): from the
// newest copy a person has not retired, at the commit a re-confirm moved it
// to, structured anchor included. So the ledger flags exactly what --stale
// would offer to settle, and settling it there clears it here.
func rulingsIn(hist []session.Checkpoint, reviewsOf map[string]map[string]session.Review, a *gitstate.Anchors) (map[string]*ruling, []string) {
	out := map[string]*ruling{}
	var order []string
	measured := map[string]bool{}
	for _, c := range hist { // newest first
		for _, f := range c.Failed {
			if !session.IsDeadEnd(f) {
				continue
			}
			k := session.ReviewKey(f)
			r := out[k]
			if r == nil {
				r = &ruling{text: f, retired: true}
				out[k] = r
				order = append(order, k)
			}
			if n := len(r.slugs); n > 0 && r.slugs[n-1] == c.Slug {
				continue // said twice in one checkpoint is still one source
			}
			r.slugs = append(r.slugs, c.Slug)
			gone, commit := reviewsOf[c.Slug][k].For(c.TS, c.Git.Commit)
			if gone {
				continue
			}
			r.retired = false
			if measured[k] {
				continue
			}
			measured[k] = true
			rec := deadend.ParseRecord(textmatch.Flatten(f))
			if d, ok := a.SinceAnchor(commit, rec.Anchor, rec.Raw); ok {
				r.drift = &d
			}
		}
	}
	return out, order
}

func askedIn(hist []session.Checkpoint, kind session.EntryKind) (map[string]*asked, []string) {
	out := map[string]*asked{}
	var order []string
	for _, c := range hist {
		list := c.Questions
		if kind == session.KindProblem {
			list = c.Blockers
		}
		for _, q := range list {
			if session.IsPlaceholder(q) {
				continue
			}
			k := session.ReviewKey(q)
			if out[k] == nil {
				out[k] = &asked{text: q}
				order = append(order, k)
			}
			if n := len(out[k].slugs); n == 0 || out[k].slugs[n-1] != c.Slug {
				out[k].slugs = append(out[k].slugs, c.Slug)
			}
		}
	}
	return out, order
}

// deadEnd renders a dead end as resume renders one: a typed record as its
// route, what happened, its tags and what to try instead; prose as it was.
func deadEnd(f string) string {
	r := deadend.ParseRecord(f)
	if !r.Typed() {
		return quote(f)
	}
	s := quote(r.Route)
	if r.Observation != "" {
		s += " — " + quote(r.Observation)
	}
	if tags := deadend.Tags(r); tags != "" {
		s += " · " + quote(tags)
	}
	if r.Alternative != "" {
		s += " — try instead: " + quote(r.Alternative)
	}
	return s
}

// citer links checkpoints from the ledger, which sits in the project's own
// folder, by the path below it. Newest first in; written oldest to newest,
// and a long run is its two ends and a count — a ruling restated in ninety
// checkpoints is cited, not listed ninety times.
func citer(scope string) func(slugs []string) string {
	prefix := session.CheckpointDir + "/" + scope + "/"
	link := func(slug string) string {
		return fmt.Sprintf("[%s](%s.md)", path.Base(slug), strings.TrimPrefix(slug, prefix))
	}
	return func(slugs []string) string {
		switch n := len(slugs); n {
		case 0:
			return ""
		case 1:
			return link(slugs[0])
		case 2:
			return link(slugs[1]) + ", " + link(slugs[0])
		default:
			return fmt.Sprintf("%s … %s (%d checkpoints)", link(slugs[n-1]), link(slugs[0]), n)
		}
	}
}

// quote is checkpoint text made safe to sit in a ledger line. Inline keeps it
// to the one line, so it cannot open a section of its own; the escapes keep it
// from forging what the ledger's own lines are made of — a strikethrough that
// marks a standing decision reversed, a link that passes for a citation, a
// code span that hides the citation after it, or markup a renderer would act
// on (emphasis, a table pipe, an entity that renders as another character) —
// while every word of it still reads. A leading list marker is escaped
// too: every quote follows a ledger "- ", and "- ⚠ ..." after it renders as a
// nested bullet, a drift flag the ledger never raised.
func quote(s string) string {
	s = ledgerEscapes.Replace(untrusted.Inline(s))
	if s == "" {
		return s
	}
	if strings.ContainsRune("#>-+", rune(s[0])) {
		return `\` + s
	}
	if d := len(s) - len(strings.TrimLeft(s, "0123456789")); d > 0 && d < len(s) && (s[d] == '.' || s[d] == ')') {
		return s[:d] + `\` + s[d:]
	}
	return s
}

var ledgerEscapes = strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`, "~", `\~`, "<", `\<`, "`", "\\`",
	"*", `\*`, "_", `\_`, "|", `\|`, "&", `\&`)
