package contextpack

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Coder8124/logos/internal/deadend"
	"github.com/Coder8124/logos/internal/gitstate"
	"github.com/Coder8124/logos/internal/ingest"
	"github.com/Coder8124/logos/internal/memory"
	"github.com/Coder8124/logos/internal/project"
	"github.com/Coder8124/logos/internal/secretary"
	"github.com/Coder8124/logos/internal/session"
	"github.com/Coder8124/logos/internal/text"
	"github.com/Coder8124/logos/internal/textmatch"
)

// Rendering is where the budget is actually spent, which is why Render takes a
// pointer: deciding what fits is not a formatting detail, it is the last step of
// assembly, and the pack records afterwards what it kept, what it dropped, and
// what it cost.
//
// Allocation order and reading order are deliberately different. The checkpoint
// leads the page because it is what a resuming agent needs first, but the
// budget is handed out with vault prose *last* — every other section is a
// handful of one-line summaries with a natural size, whereas notes are elastic
// and will absorb whatever they are given. Spending in reading order meant the
// pack routinely returned two thousand tokens of a four thousand token budget
// while still reporting notes it had dropped, which is the worst of both.

// Render writes the pack as markdown for a model to read. It fills in Budget,
// Sources, and Excluded as a side effect.
func (p *Pack) Render() string {
	p.Excluded = nil
	p.Sources = nil

	// 1. Gather each section's candidates.
	working := p.wantWorking()
	proj := p.wantProject()
	loops := p.wantLoops()

	// 2. Spend, smallest and most fixed first, so the elastic section inherits
	//    everything the others did not need.
	sp := newSpender(p.Budget.Limit)
	keptEntries := p.spendEntries(sp)
	var checkpoint string
	var keptWorking, keptProj []string
	if p.AnswerOnly {
		// Not skipped, which would hand their share on: a question would then
		// come back as long as a resume, padded with more notes.
		working, proj = nil, nil
	} else {
		checkpoint = p.spendCheckpoint(sp)
		keptWorking = sp.take(secWorking, working)
		keptProj = sp.take(secProject, proj)
	}
	keptMems := p.spendMemories(sp)
	keptLoops := sp.take(secLoops, loops)
	// Notes are gathered last because excerpting needs the room they are
	// actually left with, which only exists once the other sections have spent.
	notes, noteSlugs, saved := p.wantNotes(sp.allowance(secNotes))
	keptNotes := sp.take(secNotes, notes)
	// take counts what it was handed as the uncut cost; an excerpt was cut by
	// this pack, so what it cut is still part of what no budget would have cost.
	sp.offered += saved

	// 3. Render in the order an agent should read it.
	var b strings.Builder
	p.renderHeader(&b)
	p.renderWindow(&b)
	p.renderOtherRepo(&b)
	p.renderUnread(&b)
	p.renderStranded(&b)
	p.renderEntries(&b, keptEntries)
	if line := p.costLine(); line != "" && !p.AnswerOnly {
		fmt.Fprintf(&b, "\n_%s_\n", line)
	}
	p.renderCheckpoint(&b, checkpoint)
	p.renderWorking(&b, keptWorking)
	section(&b, "The project", keptProj, "\n")
	section(&b, "From the vault", keptNotes, "\n\n")
	section(&b, "What you've told me", keptMems, "\n")
	section(&b, "Still open", keptLoops, "\n")
	p.renderConflicts(&b)
	p.renderGaps(&b, keptWorking, keptProj, keptNotes, keptMems)

	// Sources and exclusions, now that what survived is known.
	if p.Project != nil && len(keptProj) > 0 {
		p.Sources = append(p.Sources, p.Project.Slug)
	}
	p.Sources = append(p.Sources, noteSlugs[:len(keptNotes)]...)
	for _, s := range noteSlugs[len(keptNotes):] {
		p.Excluded = append(p.Excluded, s+" (budget)")
	}
	p.noteDropped(secWorking, len(working)-len(keptWorking))
	p.noteDropped(secProject, len(proj)-len(keptProj))
	// secMemories' own dropped count is reported inside spendMemories, since
	// only that function knows the split between the pinned tier (never
	// dropped) and the ranked tail (dropped by the ordinary cutoff).
	p.noteDropped(secLoops, len(loops)-len(keptLoops))

	p.renderSources(&b)
	p.Budget.Spent = sp.spent
	p.Budget.Candidates = sp.offered
	p.Budget.By = sp.lines
	// Everything in b so far is real prose an agent has to read, and none of it
	// passed through the spender — this is the gap renderBudget used to hide.
	p.Budget.Overhead = estimate(b.String()) - p.Budget.Spent
	p.renderBudget(&b)
	return b.String()
}

func (p *Pack) renderHeader(b *strings.Builder) {
	if p.Task != "" {
		fmt.Fprintf(b, "# Context for: %s\n", oneLine(p.Task))
	} else {
		fmt.Fprintf(b, "# Context for %s\n", p.Hint)
	}
	switch {
	case p.Project != nil:
		// oneLine, as everything above the first heading is: the SessionStart
		// hook trusts that region to hold only lines the renderer wrote, and
		// a name with a newline in it would be a line it did not.
		fmt.Fprintf(b, "\nProject **%s** — last active %s.\n",
			oneLine(p.Project.Name), project.Age(p.Project.LastActive))
	case p.AnswerOnly:
		fmt.Fprintf(b, "\nProject **%s**.\n", oneLine(p.scope()))
	case p.Checkpoint != nil:
		// No project note, but there is a record of work. Saying "no project
		// matched" here would tell the agent to disregard the very thing it is
		// about to be handed; saying the note is missing promised one nothing
		// in the product writes (#133).
		fmt.Fprintf(b, "\nProject **%s** — its work history is below.\n", oneLine(p.scope()))
	default:
		hint := p.Hint
		if hint == "" {
			hint = p.Task
		}
		fmt.Fprintf(b, "\n_No project matched %q — standing context only._\n", oneLine(hint))
	}
	// Stated once, at the top, where it frames everything under it. See
	// untrusted.go for why structure alone is not enough.
	fmt.Fprintf(b, "\n%s\n", boundary)
}

// renderWindow states the time filter that ran, and what it cost.
//
// A filter nobody can see is a filter nobody can correct. The phrase is echoed
// with the dates it resolved to, so an asker who meant a different fortnight can
// tell at a glance; the count of what was set aside tells the agent there is
// more behind the filter and that asking again without a date would get it.
//
// What is deliberately absent is the content of what was excluded. Naming those
// items would put the out-of-period material back in the context window, which
// is the entire thing the filter was for.
// inferredNote marks a window the pack guessed rather than one asked for, so
// a reader does not mistake a bet about the gap since the last checkpoint for
// something they themselves said.
func (p *Pack) inferredNote() string {
	if p.WindowInferred {
		return " (inferred from the gap since your last checkpoint)"
	}
	return ""
}

func (p *Pack) renderWindow(b *strings.Builder) {
	if p.Window == nil {
		return
	}
	outside := ""
	if p.CheckpointOutside && !p.AnswerOnly {
		outside = " The checkpoint below is from outside it."
	}
	switch {
	case p.WindowEmpty && p.EntriesInWindow:
		fmt.Fprintf(b, "\n_The recorded matches below are from %s. Nothing else is, so the rest is unfiltered.%s_\n",
			p.Window, p.revivedNote())
	case p.WindowEmpty:
		fmt.Fprintf(b, "\n_Nothing recorded in %s, so this is unfiltered.%s_\n",
			p.Window, p.revivedNote())
	case p.OutOfWindow > 0:
		fmt.Fprintf(b, "\n_Filtered to %s%s — %d %s outside that period %s set aside. Call again with since: all to see %s.%s%s_\n",
			p.Window, p.inferredNote(), p.OutOfWindow, plural(p.OutOfWindow, "item", "items"),
			plural(p.OutOfWindow, "was", "were"), plural(p.OutOfWindow, "it", "them"), outside, p.revivedNote())
	case p.revivedNote() != "":
		// Not "everything recorded falls inside it": older checkpoints were
		// weighed against the task, and some may be from before the window.
		fmt.Fprintf(b, "\n_Filtered to %s%s. Nothing in it was set aside.%s%s_\n", p.Window, p.inferredNote(), outside, p.revivedNote())
	case p.CheckpointOutside:
		fmt.Fprintf(b, "\n_Filtered to %s%s. Nothing in it was set aside.%s_\n", p.Window, p.inferredNote(), outside)
	default:
		fmt.Fprintf(b, "\n_Filtered to %s%s. Everything recorded falls inside it._\n", p.Window, p.inferredNote())
	}
}

// revivedNote accounts for the older rulings weighed against the task. The
// set-aside count above never included them — they were past History's
// reach, not removed by the window — so they are stated apart from it, and a
// reader can tell "hidden by the filter" from "brought back past it". How
// they were weighed is said too: matching by keyword alone misses the same
// idea in other words, and a reader who assumes a model looked trusts a "none
// matched" it cannot back.
func (p *Pack) revivedNote() string {
	if p.ReviveErr != nil {
		return fmt.Sprintf(" Older checkpoints could not be checked against this task: %s.", inline(p.ReviveErr.Error()))
	}
	n := len(p.Revived)
	// Those are printed with the checkpoint, so without it there is nothing
	// for the note to be about; the entries search read the same dead ends.
	if p.ReviveConsidered == 0 || p.AnswerOnly {
		return ""
	}
	how := ""
	switch {
	case p.ReviveEmbedErr != nil:
		how = fmt.Sprintf(" by keyword only (the embedding model failed: %s)", inline(p.ReviveEmbedErr.Error()))
	case p.ReviveLexical:
		how = " by keyword only (no embedding model)"
	}
	if n == 0 {
		return fmt.Sprintf(" %d ruled-out %s in older checkpoints %s checked against this task%s; none matched.",
			p.ReviveConsidered, plural(p.ReviveConsidered, "approach", "approaches"), plural(p.ReviveConsidered, "was", "were"), how)
	}
	return fmt.Sprintf(" %d ruled-out %s from older checkpoints %s listed because %s this task%s.",
		n, plural(n, "approach", "approaches"), plural(n, "is", "are"), plural(n, "it matches", "they match"), how)
}

// renderOtherRepo says why a checkpoint under this name was not handed over.
// Without it the pack reads as a project nobody has worked on, and the user
// never learns that two repositories are sharing one name.
func (p *Pack) renderOtherRepo(b *strings.Builder) {
	if p.OtherRepo == "" {
		return
	}
	fmt.Fprintf(b, "\n_The latest checkpoint on **%s** came from another repository (%s); a `.logos-project` file in one keeps them apart._\n",
		inline(p.scope()), inline(p.OtherRepo))
}

// renderUnread says a newer checkpoint was there and could not be read.
// Without it an older checkpoint is presented as where work left off.
func (p *Pack) renderUnread(b *strings.Builder) {
	if n := len(p.Unread); n > 0 {
		if p.AnswerOnly {
			fmt.Fprintf(b, "\n_%d checkpoint %s could not be read — empty, or cut off partway through a save — so nothing in %s was searched. Open or delete: %s_\n",
				n, plural(n, "file", "files"), plural(n, "it", "them"), inline(strings.Join(p.Unread, ", ")))
			return
		}
		fmt.Fprintf(b, "\n_%d newer checkpoint %s could not be read — empty, or cut off partway through a save — so the one below is the latest readable, not the latest written. Open or delete: %s_\n",
			n, plural(n, "file", "files"), inline(strings.Join(p.Unread, ", ")))
	}
}

// renderStranded says the history below came from the folder an older logos
// filed this name under, and how to move it.
func (p *Pack) renderStranded(b *strings.Builder) {
	if p.Stranded != "" {
		fmt.Fprintf(b, "\n_%s_\n", session.StrandedNotice(p.strandedFor, p.Stranded))
	}
	if p.Split != "" {
		fmt.Fprintf(b, "\n_%s_\n", session.SplitNotice(p.strandedFor, p.Split))
	}
}

// spendCheckpoint charges the checkpoint against its share and returns the body
// to print. It is a single blob rather than a list, so it is trimmed rather than
// truncated by item count.
func (p *Pack) spendCheckpoint(sp *spender) string {
	c := p.Checkpoint
	if c == nil {
		sp.skip(secCheckpoint)
		return ""
	}
	// The checkpoint is budgeted in two tiers, because one of its fields has no
	// natural size and the rest do.
	//
	// State absorbs every uncommitted working note at commit time, so on a busy
	// project it is unbounded — forty standup lines of "no blockers". The
	// decisions, the ruled-out approaches, the open questions and the next step
	// are a handful of lines each and are the only part of a checkpoint that
	// cannot be reconstructed from anything else.
	//
	// Trimming the body as one blob cut from the bottom, which meant routine
	// chatter in State evicted "already tried, didn't work" — the single most
	// valuable section in the pack, and the whole reason checkpoints exist. So
	// the irreplaceable tiers are charged first and State spends what is left.
	var head, tail strings.Builder
	switch {
	case c.Task == "":
	case c.Auto:
		// An auto record's task is the person's first request, quoted, not an
		// agent's account of the session; under "They were doing" it read as one.
		fmt.Fprintf(&head, "**They asked for** (their first request, quoted): %s\n\n", inline(c.Task))
	default:
		fmt.Fprintf(&head, "**They were doing:** %s\n\n", inline(c.Task))
	}
	if why, from := p.Intent, p.IntentFrom; why != "" {
		if from == nil {
			fmt.Fprintf(&head, "**Why:** %s\n\n", inline(why))
		} else {
			who := from.Agent
			if who == "" {
				who = "an earlier agent"
			}
			fmt.Fprintf(&head, "**Why:** %s _(from %s's earlier checkpoint of this work, %s)_\n\n", inline(why), inline(who), project.Age(from.TS))
		}
	}
	// Above the session log, and charged with the fixed tier: evidence that a
	// long standup log can evict is evidence the next agent regenerates by hand.
	safeToContinue(&head, c, p)
	inferredFromTranscript(&head, c, !p.NoDistilOffer)
	list(&tail, "Decided", p.withDisputes(session.KindDecision, c.Decisions))
	// The most valuable lines in the pack: what has already been ruled out.
	failures(&tail, "Already tried, didn't work", c.Failed, p)
	list(&tail, "Still open", p.withDisputes(session.KindQuestion, c.Questions))
	list(&tail, "Files touched", c.Files)
	// Predecessors' dead ends, attributed. Cheap — a line each — and the only
	// thing in an old checkpoint that is still true.
	if older, srcs := p.priorFailures(); len(older) > 0 {
		fmt.Fprintf(&tail, "**Ruled out earlier in this project:**\n")
		for i, it := range older {
			fmt.Fprintf(&tail, "- %s\n", inline(it))
			sourceLine(&tail, srcs[i])
		}
		tail.WriteString("\n")
	}
	if revived := p.revivedLines(); len(revived) > 0 {
		list(&tail, "Ruled out earlier, and matching this task", revived)
	}
	// With no window line to carry it, the account of what was weighed sits
	// under what came back, so a since: all resume still says it looked.
	if note := p.revivedNote(); note != "" && p.Window == nil {
		fmt.Fprintf(&tail, "_%s_\n\n", strings.TrimSpace(note))
	}
	staleHint(&tail, p)
	if earlier := p.priorDecisions(); len(earlier) > 0 {
		list(&tail, "Decided earlier in this project", earlier)
	}
	if c.Next != "" {
		if m, ok := overtaken(c.Next, c.TS, p.all()); ok {
			// The plan is not printed. An agent handed "next step: X" acts on X,
			// and a caveat underneath does not reliably stop it — so the line
			// that would send it back into abandoned work is replaced by the
			// statement that abandoned it.
			fmt.Fprintf(&tail, "**Next step:** _the plan recorded here was overtaken — %s_\n",
				oneLine(m.Text))
			p.Excluded = append(p.Excluded, "the checkpoint's next step (superseded by a later decision)")
		} else {
			fmt.Fprintf(&tail, "**Next step:** %s\n", inline(c.Next))
		}
	}
	// After the next step, so it is plain which work that step belongs to.
	if other := p.otherOpenWork(); len(other) > 0 {
		if c.Next != "" {
			tail.WriteString("\n")
		}
		// Not list: it would leave a blank line after the last section of the
		// checkpoint, where the next step has none.
		tail.WriteString("**Other open work on this project:**\n")
		for _, it := range other {
			fmt.Fprintf(&tail, "- %s\n", inline(it))
		}
	}

	allowance := sp.allowance(secCheckpoint)
	fixed := head.String() + tail.String()
	state, trimmed := "", false
	if s := strings.TrimSpace(c.State); s != "" {
		room := allowance - estimate(fixed)
		if room <= 0 {
			trimmed = true
		} else if state, trimmed = fit(s, room); state != "" {
			state = block(state) + "\n\n"
		}
	}
	if trimmed {
		p.Excluded = append(p.Excluded, "part of the checkpoint's session log (budget)")
	}

	text := head.String() + state + tail.String()
	cost := estimate(text)
	// Offered at its untrimmed size: the session log fit cut is exactly the
	// part of the checkpoint the budget saved. Never less than what was charged,
	// since the trim marker can make a barely-cut checkpoint cost more.
	uncut := fixed
	if s := strings.TrimSpace(c.State); s != "" {
		uncut = head.String() + block(s) + "\n\n" + tail.String()
	}
	sp.offered += max(cost, estimate(uncut))
	sp.spent += cost
	sp.carry = max(0, allowance-cost)
	dropped := 0
	if trimmed {
		dropped = 1
	}
	sp.lines = append(sp.lines, Line{Section: secCheckpoint, Tokens: cost, Items: 1, Dropped: dropped})
	if c.Slug != "" {
		p.Sources = append(p.Sources, c.Slug)
	}
	return text
}

// safeToContinue prints what the last agent demonstrated, what it knows is
// broken, and the commands that produced the evidence.
//
// It goes ahead of the prose because it answers the question a resuming agent
// has first and a state paragraph never answers: which of this is checked? "Auth
// is done" reads the same whether a test proved it or the author believed it
// while the context ran out, so an agent handed only prose either re-verifies
// everything or trusts a sentence — and trusting the sentence is how a session
// inherits a foundation that was never true.
//
// Verified leads, blockers follow, commands last. What is standing decides what
// to do next; what is broken qualifies it; the invocations only matter once the
// agent has picked a claim it wants to re-run for itself.
func safeToContinue(b *strings.Builder, c *session.Checkpoint, p *Pack) {
	reader := p.Reader
	if len(c.Verified) == 0 && len(c.Blockers) == 0 && len(c.Commands) == 0 {
		return // nothing was verified, or the checkpoint predates these fields
	}
	// Who checked, when it was not the agent reading this. The pack names the
	// author once at the top, which within one tool is redundancy and across
	// two is the whole difference between a claim someone established and a
	// claim another toolchain established in an environment this one has not
	// got.
	verified := "Verified — safe to continue from"
	if reader != "" && c.Agent != "" && reader != c.Agent {
		// Plain, not bold: verifiedList wraps the whole heading in bold, and a bold name
		// inside it closes the wrapper early and leaves stray markers.
		verified = fmt.Sprintf("Verified by %s, not by you — safe to continue from", inline(c.Agent))
	}
	verifiedList(b, verified, c)
	list(b, "Known broken — do not build on it", p.withDisputes(session.KindProblem, c.Blockers))
	// An auto checkpoint's commands are what ran, with no claim they showed
	// anything; the activity log does not keep their results.
	if c.Auto {
		list(b, "Commands run — results not recorded", c.Commands)
		return
	}
	list(b, "Shown by running", c.Commands)
}

// verifiedList is list for the verified lines, with the ones that name a
// command the session's activity log never saw run marked as such. Marked on
// the line, not gathered under a heading of their own: a budget trim can
// separate a heading from what it qualifies, and it is the line that gets
// built on.
func verifiedList(b *strings.Builder, heading string, c *session.Checkpoint) {
	if len(c.Verified) == 0 {
		return
	}
	unseen := map[string]bool{}
	for _, u := range c.Unseen {
		unseen[u] = true
	}
	fmt.Fprintf(b, "**%s:**\n", heading)
	for _, it := range c.Verified {
		fmt.Fprintf(b, "- %s", inline(it))
		if unseen[it] {
			b.WriteString(" — _unverified: the activity log never saw this run_")
		}
		b.WriteString("\n")
	}
	b.WriteString("\n")
}

// inferredFromTranscript shows what an agent read out of an auto record's
// transcript, or offers the reading when nobody has done it yet.
//
// Every heading says "inferred" and "not a ruling", not just the first, because
// a budget trim or a skim can separate a line from a caveat above it, and an
// inferred dead end read as a stated one is a route the next agent never tries
// again on a reader's guess.
//
// The offer is a line, not the evidence: the transcript costs tokens, and only
// the agent in front of the task knows whether that session bears on it.
func inferredFromTranscript(b *strings.Builder, c *session.Checkpoint, offer bool) {
	if !c.Auto {
		return
	}
	in := c.Inferred
	if !in.Empty() {
		by := in.By
		if by == "" {
			by = "an agent"
		}
		note := fmt.Sprintf("inferred from the transcript by %s, unverified — not a ruling", inline(by))
		list(b, "What they wanted, "+note, in.Wanted)
		list(b, "Worked, "+note, in.Verified)
		list(b, "Didn't work, "+note, in.Failed)
		list(b, "Decided, "+note, in.Decided)
	}
	// Offered only where harvest will serve it: a record that never counted
	// its transcript's turns cannot say which are its own.
	if !offer {
		return
	}
	if _, _, ok := ingest.AutoTranscript(*c); !ok || c.Slug == "" || c.Turns == 0 {
		return
	}
	switch {
	case in == nil:
		fmt.Fprintf(b, "_Its transcript may hold more: if it bears on your task, call ingest_harvest with session %q, then ingest_distil._\n\n", c.Slug)
	case in.Turns < c.Turns:
		// The session went on after it was read, and the reading above says
		// nothing about what followed; left unsaid, it reads as the whole story.
		fmt.Fprintf(b, "_This session went on after it was read (%d transcript turns then, %d now); if it bears on your task, ingest_harvest %q again, then ingest_distil._\n\n", in.Turns, c.Turns, c.Slug)
	}
}

// renderCheckpoint leads the pack: it is the one section nothing else can
// reconstruct. Everything below it is retrievable; this is testimony.
func (p *Pack) renderCheckpoint(b *strings.Builder, body string) {
	c := p.Checkpoint
	if c == nil || body == "" {
		return
	}
	who := c.Agent
	if who == "" {
		who = "an agent"
	}
	fmt.Fprintf(b, "\n## Where we left off\n\nLast checkpoint by **%s**, %s", inline(who), project.Age(c.TS))
	if c.HandoffTo != "" {
		fmt.Fprintf(b, ", handed off to **%s**", inline(c.HandoffTo))
	}
	b.WriteString(".")
	// AutoClosed checkpoints are machine-written, not a real stopping point an
	// agent chose — see session.CloseAbandoned. Said here, not only in State,
	// because State is the part of the pack most likely to be trimmed by the
	// budget, and "this was not a real handoff" is not safe to lose.
	if c.AutoClosed {
		b.WriteString(" This was closed automatically after the session went silent, not by the agent that did the work — treat it as an interrupted session, not a deliberate stop.")
	}
	// Said here for the same reason as AutoClosed: the budget can trim State,
	// and this is the line that stops a record of what ran passing for a
	// handoff.
	if c.Auto {
		b.WriteString(" " + session.AutoLabel + ": the session ended without a checkpoint, so this lists what ran, not what worked or was ruled out.")
	}
	// A checkpoint borrowed from the project because this worktree has none of
	// its own. Said plainly, because the failure it prevents is an agent reading
	// another tree's stopping place as its own and "continuing" work it never
	// started.
	if p.Inherited && p.Worktree != "" {
		fmt.Fprintf(b, " This is the project's own last checkpoint, not this worktree's — "+
			"nothing has been checkpointed in **%s** yet, so treat it as where the "+
			"repository stood, not where you stopped.", inline(p.Worktree))
	}
	// What the repository was, as distinct from what the agent said about it.
	// An arriving agent can check this out and be standing where the decisions
	// were made, which is the difference between "this was true then" and "this
	// was true at a3f9c2".
	if s := c.Git.Summary(); s != "" {
		fmt.Fprintf(b, "\n\n**Repository was:** %s", s)
		if c.Git.Subject != "" {
			fmt.Fprintf(b, " — %q", oneLine(c.Git.Subject))
		}
		if c.Git.Worktree != "" {
			// Same project, divergent parallel state, which is exactly where a
			// handoff goes wrong silently.
			fmt.Fprintf(b, "\n**In worktree:** %s", c.Git.Worktree)
		}
		// Was, and is. Age is not the signal — a checkpoint an hour old can
		// describe a tree forty commits and a release ago — so the pack says
		// where the reader is actually standing whenever that is somewhere else.
		if d := p.Drifted; d != nil {
			fmt.Fprintf(b, "\n**You are on:** %s — the tree has moved since, so treat the state above as where it was, not where it is", inline(d.Summary()))
		}
	}
	// A checkpoint that has sat for a fortnight describes a situation that may
	// have moved. Saying so costs a clause and stops the next agent treating a
	// stale plan as the current one.
	if daysOld(c.TS) >= staleAfterDays {
		fmt.Fprintf(b, " That was %s — treat the plan below as a starting point, not the current state.", humanAge(c.TS))
	}
	// "10 files uncommitted" and not which ten sends the next agent to run git
	// status to find out what the checkpoint already recorded. These are the
	// paths the repository reported rather than the ones the agent claimed to
	// have touched, and the list is capped, so a capped one says how much it is
	// not showing instead of reading as the whole.
	b.WriteString("\n\n")
	if len(c.Git.Files) > 0 {
		heading := "Uncommitted then"
		if c.Git.Dirty > len(c.Git.Files) {
			heading = fmt.Sprintf("Uncommitted then (%d of %d)", len(c.Git.Files), c.Git.Dirty)
		}
		// list ends with the blank line the body needs after it.
		list(b, heading, c.Git.Files)
	}
	fmt.Fprintf(b, "%s\n", body)
}

func (p *Pack) wantWorking() []string {
	want := make([]string, 0, len(p.Working))
	multi := len(p.workingAuthors()) > 1
	// The section header carries the age of the *oldest* note, which is the
	// right warning to lead with and quietly wrong about every other line when
	// the notes are spread out. A run of notes covering six weeks reads as six
	// weeks old throughout, so once they span more than a day each one says when
	// it was written.
	spread := p.workingSpansDays()
	for _, n := range p.Working {
		// Attribute when more than one agent contributed. Which of them found a
		// thing is part of the finding: an agent that inherits "the vendor says
		// it cannot be tuned" without knowing who established that cannot judge
		// how hard to lean on it. With a single author the name goes in the
		// heading instead, because repeating it on every line is noise.
		line := "- "
		if spread {
			if d := shortDate(n.TS); d != "" {
				line += d + " — "
			}
		}
		if multi && n.Agent != "" {
			line += "(" + inline(n.Agent) + ") "
		}
		// Deliberately not clipped to a line length. A working note is a
		// finding an agent chose to write down — often the reason a whole
		// approach was abandoned — and truncating it mid-sentence destroys
		// exactly the part that was worth keeping. If it does not fit, the
		// budget should say so; a hard character cap says nothing.
		want = append(want, line+flatten(n.Text))
	}
	return want
}

// workingAuthors lists the distinct agents that left uncommitted notes, oldest
// contribution first.
func (p *Pack) workingAuthors() []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range p.Working {
		if n.Agent != "" && !seen[n.Agent] {
			seen[n.Agent] = true
			out = append(out, n.Agent)
		}
	}
	return out
}

// renderWorking prints uncommitted work with the two things that decide how far
// to trust it: who wrote it, and how old it is.
//
// Age is the one this benchmark was built around. Uncommitted notes carry
// urgency in their wording — "about sixteen days before the freeze" — and
// nothing in the note says when that was true. Handed over undated, a fortnight
// later, that sentence is an active lie about a schedule. Every memory system
// tested had this failure; it is cheap to fix and nobody does it.
func (p *Pack) renderWorking(b *strings.Builder, items []string) {
	if len(items) == 0 {
		return
	}
	b.WriteString("\n## Recorded since, not yet checkpointed\n")

	var meta []string
	if authors := p.workingAuthors(); len(authors) == 1 {
		meta = append(meta, "by **"+authors[0]+"**")
	} else if len(authors) > 1 {
		meta = append(meta, "by **"+strings.Join(authors, "**, **")+"**")
	}
	if oldest := p.oldestWorking(); oldest > 0 {
		age := humanAge(oldest)
		if daysOld(oldest) >= staleAfterDays {
			age += " — may be out of date; check before acting on it"
		}
		meta = append(meta, age)
	}
	// Notes the vault never got, said here rather than nowhere. note_progress
	// is sold on one promise — a line survives the agent's context running out
	// — and a line held only in .logos/index.db does not, because the user is
	// told that file is safe to delete. The write that failed reported it to an
	// agent that has since exited; this is the next reader, and until now it
	// was shown work at risk as though it were on disk.
	if n := p.strandedWorking(); n > 0 {
		meta = append(meta, fmt.Sprintf("**%d not yet saved to the vault** — run `logos index` to write %s out",
			n, itOrThem(n)))
	}
	if len(meta) > 0 {
		fmt.Fprintf(b, "\n_%s. Never checkpointed._\n", strings.Join(meta, ", "))
	}
	b.WriteString("\n" + strings.Join(items, "\n") + "\n")
}

// strandedWorking counts the working notes that reached the index and not the
// vault. Normally zero.
func (p *Pack) strandedWorking() int {
	var n int
	for _, w := range p.Working {
		if w.Unflushed {
			n++
		}
	}
	return n
}

func itOrThem(n int) string {
	if n == 1 {
		return "it"
	}
	return "them"
}

// priorFailures collects what earlier checkpoints ruled out, attributed to
// whoever ruled it out and skipping anything the current checkpoint already
// repeats.
func (p *Pack) priorFailures() (lines, sources []string) {
	seen := map[string]bool{}
	if p.Checkpoint != nil {
		for _, f := range p.Checkpoint.Failed {
			seen[normalizeKey(f)] = true
		}
	}
	var out, srcs []string
	for _, c := range p.History {
		for _, f := range c.Failed {
			k := normalizeKey(f)
			if seen[k] || !session.IsDeadEnd(f) {
				continue
			}
			seen[k] = true
			who := c.Agent
			if who == "" {
				who = "an earlier agent"
			}
			line := fmt.Sprintf("(%s) %s%s", who, flatten(f), p.disputed(session.KindDeadEnd, f))
			if d := p.RulingDrift[k]; d != nil {
				line += " — ⚠ " + d.Note()
			}
			out = append(out, line)
			srcs = append(srcs, p.RulingSources[k])
		}
	}
	return out, srcs
}

// revivedLines renders the rulings brought back past History, each with its
// age, and "outside the window" on any from before it, so none of them can be
// read as a ruling from the period the pack is about. Each carries its drift
// like the rest: these are the oldest rulings in the pack, the likeliest to
// have been overtaken by the code.
func (p *Pack) revivedLines() []string {
	out := make([]string, 0, len(p.Revived))
	for _, r := range p.Revived {
		who := r.Agent
		if who == "" {
			who = "an earlier agent"
		}
		where := ""
		if p.Window != nil && !p.WindowEmpty && !p.Window.Contains(r.TS) {
			where = ", outside the window"
		}
		line := fmt.Sprintf("(%s, %s%s) %s", who, project.Age(r.TS), where, flatten(r.Text)) + p.disputed(session.KindDeadEnd, r.Text)
		if d := p.RulingDrift[normalizeKey(r.Text)]; d != nil {
			line += " — ⚠ " + d.Note()
		}
		out = append(out, line)
	}
	return out
}

// staleHint names the one command that settles the drift warnings above, and
// what it already settled. A warning that recurs on every resume with no way
// to answer it is one the reader learns to skip, and then it is skipped on the
// day it is right.
func staleHint(b *strings.Builder, p *Pack) {
	var rulings, mems int
	for _, d := range p.RulingDrift {
		if d != nil {
			rulings++
		}
	}
	// Memories too, since --stale offers them: a drift note on a procedure
	// with no hint beside it is the unanswerable warning again. By id, as one
	// memory can be both pinned and related.
	seen := map[int64]bool{}
	for _, m := range p.all() {
		if m.Drift != nil && !seen[m.ID] {
			seen[m.ID] = true
			mems++
		}
	}
	var what []string
	if rulings > 0 {
		what = append(what, fmt.Sprintf("%d %s", rulings, plural(rulings, "ruling", "rulings")))
	}
	if mems > 0 {
		what = append(what, fmt.Sprintf("%d %s", mems, plural(mems, "memory", "memories")))
	}
	if n := rulings + mems; n > 0 {
		fmt.Fprintf(b, "_%s may be out of date — `logos review --stale` to keep, retire or re-confirm %s._\n\n",
			strings.Join(what, " and "), itOrThem(n))
	}
	if p.Retired > 0 {
		fmt.Fprintf(b, "_%d %s retired with `logos review --stale` left out._\n\n", p.Retired, plural(p.Retired, "ruling", "rulings"))
	}
	if p.Settled > 0 {
		fmt.Fprintf(b, "_%d %s that later sessions replaced or closed left out; `recall` still finds them._\n\n", p.Settled, plural(p.Settled, "entry", "entries"))
	}
	if p.SettledErr != nil {
		fmt.Fprintf(b, "_Could not work out which entries later sessions replaced or closed (%s), so all are shown as recorded._\n\n", inline(p.SettledErr.Error()))
	}
}

// priorDecisions is what earlier checkpoints decided, newest first, attributed
// and dated. Only the latest checkpoint's decisions used to be handed over, so a
// settled question was forgotten as soon as one more checkpoint landed without
// restating it — while the dead ends from the same checkpoint were carried
// forward — and the next agent re-opened it.
//
// Unlike a dead end, a decision can be reversed, so one is dropped when a later
// checkpoint decided the same question again, or when a newer memory calls it
// off (see overtaken). Handing over both sides is handing over a choice that
// was already made the other way.
//
// A decision that held long enough to become project memory is listed first,
// once, as that memory, and the checkpoint lines it came from are not.
func (p *Pack) priorDecisions() []string {
	seen := map[string]bool{}
	var later []map[string]bool
	if p.Checkpoint != nil {
		for _, d := range p.Checkpoint.Decisions {
			seen[session.DecisionKey(d)] = true
			later = append(later, textmatch.Subject(d))
		}
	}
	var out []string
	for _, m := range p.Promoted {
		k := session.DecisionKey(m.Text)
		if seen[k] {
			continue
		}
		seen[k] = true
		if decidedAgain(textmatch.Subject(m.Text), later) {
			continue
		}
		from := "project memory"
		if n := p.PromotedFrom[m.ID]; n > 0 {
			from = fmt.Sprintf("project memory, from %d checkpoints", n)
		}
		out = append(out, fmt.Sprintf("(%s) %s", from, flatten(m.Text))+p.disputed(session.KindDecision, m.Text))
	}
	if p.PromotedErr != nil {
		out = append(out, fmt.Sprintf("(could not read the decisions promoted to project memory: %v)", p.PromotedErr))
	}
	said := p.decisionsSaid()
	for _, d := range said {
		if seen[d.key] || d.decidedAgain(said) {
			continue
		}
		if _, ok := overtaken(d.text, d.c.TS, p.all()); ok {
			continue
		}
		who := d.c.Agent
		if who == "" {
			who = "an earlier agent"
		}
		out = append(out, fmt.Sprintf("(%s, %s) %s", who, project.Age(d.c.TS), flatten(d.text))+p.disputed(session.KindDecision, d.text))
	}
	return out
}

// saidDecision is a decision in the checkpoints the pack carries, at its
// newest recording. recorded and held count checkpoints back from the newest:
// where it was last recorded, and where it was last recorded or confirmed.
type saidDecision struct {
	key, text      string
	subject        map[string]bool
	c              *session.Checkpoint
	recorded, held int
}

// decidedAgain is whether another decision on the same question was recorded
// after this one was last said. Two recorded together are both standing,
// however much they share, and so is one a session confirmed since.
func (d saidDecision) decidedAgain(said []saidDecision) bool {
	for _, o := range said {
		if o.recorded < d.held && o.key != d.key && textmatch.Overlap(d.subject, o.subject) >= textmatch.Related {
			return true
		}
	}
	return false
}

// decisionsSaid is every decision in the pack's checkpoints, newest first. The
// checkpoint work resumes from takes its place by date and not at the head:
// one that only updates earlier entries can be newer than it, and the decision
// such a checkpoint recorded is the later word.
func (p *Pack) decisionsSaid() []saidDecision {
	var cps []*session.Checkpoint
	main := p.Checkpoint
	for i := range p.History {
		c := &p.History[i]
		if main != nil && (c.TS < main.TS || c.TS == main.TS && c.Slug <= main.Slug) {
			cps, main = append(cps, main), nil
		}
		cps = append(cps, c)
	}
	if main != nil {
		cps = append(cps, main)
	}
	at := map[string]int{}
	for i, c := range cps {
		at[c.Slug] = i
	}
	seen := map[string]bool{}
	var out []saidDecision
	for i, c := range cps {
		for _, text := range c.Decisions {
			k := session.DecisionKey(text)
			if k == "" || seen[k] {
				continue
			}
			seen[k] = true
			d := saidDecision{key: k, text: text, subject: textmatch.Subject(text), c: c, recorded: i, held: i}
			if s := p.standings.Of(session.RefOf(session.KindDecision, text)); s != nil {
				for _, slug := range s.Slugs {
					if j, here := at[slug]; here {
						d.held = min(d.held, j)
					}
				}
			}
			out = append(out, d)
		}
	}
	return out
}

func decidedAgain(subject map[string]bool, later []map[string]bool) bool {
	for _, l := range later {
		if textmatch.Overlap(subject, l) >= textmatch.Related {
			return true
		}
	}
	return false
}

// otherOpenWork is the earlier checkpoints that stopped on a different task with
// a next step still written down, newest first, one per task. Latest-wins alone
// hid them: a CSS fix checkpointed a second after a half-done payments
// migration restored every later session to the CSS, and the migration was not
// mentioned again. An earlier checkpoint of a task a newer one carries on is
// that task's past, not other work, so only each task's newest counts.
func (p *Pack) otherOpenWork() []string {
	if p.Checkpoint == nil {
		return nil
	}
	seen := map[string]bool{normalizeKey(p.Checkpoint.Task): true}
	var out []string
	for _, c := range p.History {
		// One that only updates earlier entries has no next step to offer, and
		// must not stand in for the checkpoint of the same task that does.
		if c.OnlyUpdates() {
			continue
		}
		k := normalizeKey(c.Task)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		if strings.TrimSpace(c.Next) == "" {
			continue
		}
		who := c.Agent
		if who == "" {
			who = "an earlier agent"
		}
		out = append(out, fmt.Sprintf("(%s, %s) %s — next: %s", who, project.Age(c.TS), flatten(c.Task), flatten(c.Next)))
	}
	return out
}

func normalizeKey(s string) string {
	// The key `logos review --stale` files its verdicts under: were the two
	// to differ, a retire would quietly stop matching the ruling it named.
	return session.ReviewKey(s)
}

// all is every memory the pack is carrying, preferences and pins included.
func (p *Pack) all() []memory.Memory {
	out := append([]memory.Memory{}, p.Related...)
	out = append(out, p.Preferences...)
	return append(out, p.Pinned...)
}

func (p *Pack) oldestWorking() int64 {
	var oldest int64
	for _, n := range p.Working {
		if n.TS > 0 && (oldest == 0 || n.TS < oldest) {
			oldest = n.TS
		}
	}
	return oldest
}

// workingSpansDays reports whether the uncommitted notes cover more than a
// single day, which is when one age for the whole section stops describing any
// particular line in it.
func (p *Pack) workingSpansDays() bool {
	var oldest, newest int64
	for _, n := range p.Working {
		if n.TS <= 0 {
			continue
		}
		if oldest == 0 || n.TS < oldest {
			oldest = n.TS
		}
		if n.TS > newest {
			newest = n.TS
		}
	}
	return oldest > 0 && newest-oldest > 86400
}

func (p *Pack) wantProject() []string {
	pr := p.Project
	if pr == nil {
		return nil
	}
	var want []string
	for _, g := range clip(pr.Goals, 6) {
		want = append(want, "- goal: "+oneLine(g))
	}
	for i, item := range pr.Progress {
		if i >= maxListed {
			break
		}
		want = append(want, fmt.Sprintf("- %s: %s", project.Age(item.TS), oneLine(item.Text)))
	}
	if len(pr.People) > 0 {
		var names []string
		for _, r := range pr.People {
			names = append(names, r.Title)
		}
		want = append(want, "- people: "+strings.Join(names, ", "))
	}
	// A memory the pack is going to render properly further down is not listed
	// here as well. "What you've told me" carries the source, date and
	// confidence; this line carries none of them, comes first, and was printing
	// the same sentence a second time for every fact the project profile and
	// retrieval both found — which on a small pack was most of them.
	elsewhere := p.renderedMemories()
	shown := 0
	for _, m := range pr.Memories {
		if shown >= maxListed {
			break
		}
		if elsewhere[m.ID] {
			continue
		}
		want = append(want, fmt.Sprintf("- known: (%s) %s", m.Kind, oneLine(m.Text)))
		shown++
	}
	return want
}

// wantNotes returns vault prose chunks and their slugs in the same order. Every
// chunk carries its slug so the consumer can cite the note rather than restate
// it as if it were its own knowledge.
func (p *Pack) wantNotes(allowance int) ([]string, []string, int) {
	type entry struct{ head, body string }
	entries := make([]entry, 0, len(p.Notes))
	costs := make([]int, 0, len(p.Notes))
	slugs := make([]string, 0, len(p.Notes))
	for _, h := range p.Notes {
		head := fmt.Sprintf("### %s  `%s`", inline(h.Title), inline(h.Slug))
		if h.Via != "" {
			head += fmt.Sprintf("\n_reached through the graph from %s — not a direct match_", inline(h.Via))
		}
		body := strings.TrimSpace(h.Body)
		entries = append(entries, entry{head, body})
		costs = append(costs, estimate(head+"\n\n"+block(body)))
		slugs = append(slugs, h.Slug)
	}
	ceiling := excerptCaps(costs, allowance)
	terms := textmatch.Subject(p.Task + " " + p.Hint)
	want := make([]string, 0, len(entries))
	saved := 0
	for i, e := range entries {
		chunk := e.head + "\n\n" + block(e.body)
		if ceiling > 0 && costs[i] > ceiling {
			// Leave room for the head and the excerpt line, which are ours.
			ex, cut := excerptBody(e.body, terms, ceiling-estimate(e.head)-40)
			if cut {
				chunk = e.head + "\n" + excerptLine(estimate(ex), estimate(e.body), p.Notes[i].Slug) + "\n\n" + block(ex)
				saved += costs[i] - estimate(chunk)
			}
		}
		want = append(want, chunk)
	}
	return want, slugs, saved
}

// wantMemories renders what the assistant has been told, with the provenance
// that decides how much to trust it. A preference stated by hand and one
// inferred from a passing remark should not read identically.
//
// Facts carry the date they were recorded, because a great many of them are
// written relative to the moment of writing. "Signed the manufacturing
// agreement today" is a complete statement when said and an unanswerable one a
// month later: three such facts, recorded weeks apart, arrive as three
// identical claims about today and the reader cannot order them. The date is
// what makes the sentence mean again what it meant when it was written.
//
// Preferences do not get one. A preference is not an event — "bring me
// proposals as bullet points" is as true now as when it was said — and dating it
// invites a reader to discount it for age.
// renderedMemories is the set of ids the memory sections will print in full.
// Built from the same three slices wantMemories and wantPinned draw on, so the
// two cannot drift into disagreeing about what has already been said.
func (p *Pack) renderedMemories() map[int64]bool {
	seen := map[int64]bool{}
	for _, group := range [][]memory.Memory{p.Pinned, p.Preferences, p.Related} {
		for _, m := range group {
			seen[m.ID] = true
		}
	}
	return seen
}

func (p *Pack) wantMemories() []string {
	var want []string
	seen := map[int64]bool{}
	// Pinned memories get their own tier in spendMemories and their own
	// "pinned" framing in wantPinned; skip them here so a pinned preference or
	// fact does not print twice.
	for _, m := range p.Pinned {
		seen[m.ID] = true
	}
	for _, m := range p.Preferences {
		if seen[m.ID] {
			continue
		}
		want = append(want, fmt.Sprintf("- preference: %s%s  _(%s)_", oneLine(m.Text), m.DriftNote(), inline(m.Source)))
		seen[m.ID] = true
	}
	for _, m := range p.Related {
		if seen[m.ID] {
			continue
		}
		meta := inline(m.Source)
		if d := shortDate(m.Created); d != "" {
			meta += ", " + d
		}
		want = append(want, fmt.Sprintf("- %s: %s%s  _(%s, confidence %.2f)_",
			m.Kind, oneLine(m.Text), m.DriftNote(), meta, m.Confidence))
	}
	return want
}

// wantPinned renders what the user pinned, tagged as such — the tag is the
// point: an agent reading "pinned" alongside a memory should read it as an
// instruction the user made deliberately, not as a strong ranking result.
func (p *Pack) wantPinned() []string {
	want := make([]string, 0, len(p.Pinned))
	for _, m := range p.Pinned {
		want = append(want, fmt.Sprintf("- %s (pinned): %s%s  _(%s)_", m.Kind, oneLine(m.Text), m.DriftNote(), inline(m.Source)))
	}
	return want
}

// spendMemories charges the memories section in two tiers, the same shape as
// spendCheckpoint and for the same reason: one part of this section has no
// natural size limit relative to the other.
//
// A pin is a promise, not a suggestion — the whole feature is "include this
// regardless of relevance score", and a context pack that pins something and
// then drops it for space would make pinning indistinguishable from a very
// high salience score, which is a feature that already existed. So pinned
// items are charged unconditionally, in full, before anything else touches
// this section's allowance. If pinned items alone exceed the section's entire
// share, the ranked tail simply gets nothing this pass — an explicit, reported
// choice (see the Dropped count below) rather than a half-trimmed pinned
// memory or a silent truncation nobody could predict.
func (p *Pack) spendMemories(sp *spender) []string {
	pinned := p.wantPinned()
	ranked := p.wantMemories()

	allowance := sp.allowance(secMemories)
	pinnedCost := 0
	for _, s := range pinned {
		pinnedCost += estimate(s)
	}
	sp.offered += pinnedCost
	for _, chunk := range ranked {
		sp.offered += estimate(chunk)
	}

	var keptRanked []string
	used := pinnedCost
	if room := allowance - pinnedCost; room > 0 {
		rankedUsed := 0
		for _, chunk := range ranked {
			cost := estimate(chunk)
			if rankedUsed+cost > room && len(keptRanked) > 0 {
				break
			}
			keptRanked = append(keptRanked, chunk)
			rankedUsed += cost
		}
		used += rankedUsed
	}

	sp.carry = max(0, allowance-used)
	sp.spent += used
	dropped := len(ranked) - len(keptRanked)
	if len(pinned) > 0 || len(ranked) > 0 {
		sp.lines = append(sp.lines, Line{
			Section: secMemories, Tokens: used, Items: len(pinned) + len(keptRanked), Dropped: dropped,
		})
	}
	p.noteDropped(secMemories, dropped)

	return append(append([]string{}, pinned...), keptRanked...)
}

func (p *Pack) wantLoops() []string {
	want := make([]string, 0, len(p.OpenLoops))
	for _, c := range p.OpenLoops {
		want = append(want, "- "+loopLine(c))
	}
	return want
}

func loopLine(c secretary.Commitment) string {
	s := oneLine(c.Text)
	if c.Who != "" {
		s += " (" + c.Who + ")"
	}
	if c.DueHint != "" {
		s += " — due " + c.DueHint
	}
	return s
}

func section(b *strings.Builder, heading string, items []string, sep string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "\n## %s\n\n", heading)
	b.WriteString(strings.Join(items, sep) + "\n")
}

// renderConflicts reports disagreement rather than resolving it.
//
// Supersession is a different case and is handled by dropping the older value:
// where two statements about the same thing are separated in time, the later
// one is the answer. Here there is no ordering to lean on, so both stay and the
// agent is told to check. Silently picking one is the failure mode this exists
// to prevent — it produces a confident answer with a citation attached, which
// is the hardest kind of wrong to catch.
func (p *Pack) renderConflicts(b *strings.Builder) {
	if len(p.Conflicts) == 0 && len(p.Superseded) == 0 {
		return
	}
	b.WriteString("\n## Not settled\n\n")
	for _, c := range p.Conflicts {
		fmt.Fprintf(b, "- **Sources conflict** — %s. Both are in the vault; neither supersedes the other.\n", c)
	}
	// Deliberately without the superseded text.
	//
	// Reprinting it to be transparent put the dead value back into the context
	// window, which is the entire thing suppression exists to prevent — the
	// agent reads "$199" and has no reason to care that a caption called it
	// superseded. What the agent needs is that the figure moved, so it does not
	// treat one number as though it had always been true; the old value itself
	// is history, and history is available on request.
	if n := len(p.Superseded); n > 0 {
		oldest := p.Superseded[0].Created
		for _, m := range p.Superseded {
			if m.Created < oldest {
				oldest = m.Created
			}
		}
		fmt.Fprintf(b, "- This changed: %d earlier %s superseded by what is above, going back to %s. "+
			"The values shown are the current ones; ask for the history if the change matters.\n",
			n, plural(n, "statement was", "statements were"), project.Age(oldest))
	}
}

// renderGaps says when the store has nothing, instead of letting a neighbouring
// fact stand in as an answer.
//
// This is the failure every system benchmarked shares, and the one with the
// worst consequence. Asked about a warranty period it never recorded, a store
// returns the manufacturing agreement — topically adjacent, retrieved with a
// respectable score, and not an answer. The agent has no way to tell the
// difference between "here is what you asked for" and "here is the nearest
// thing I had", so it answers the user from the nearest thing.
//
// Note the asymmetry with the rest of the pack: everywhere else the cost of
// being wrong is a wasted section, and here it is a fabricated answer. So this
// fires on weak retrieval rather than on empty retrieval.
func (p *Pack) renderGaps(b *strings.Builder, working, proj, notes, mems []string) {
	if p.Checkpoint != nil || len(working) > 0 || len(proj) > 0 || len(p.Entries) > 0 {
		return // there is real work here; the question is not unanswered
	}
	if len(notes) > 0 {
		return // vault prose is substantive enough to stand as an answer
	}

	// Getting memories back means retrieval found *something*; it does not mean
	// it found what was asked for. answered() is what separates the two.
	if len(mems) > 0 && answered(p.Task, p.all()) {
		return
	}
	switch {
	case len(mems) == 0:
		b.WriteString("\n## Nothing recorded\n\n")
		fmt.Fprintf(b, "_No record bears on %q — say so rather than inferring an answer._\n",
			oneLine(p.Task))
	default:
		b.WriteString("\n## Possibly not recorded\n\n")
		fmt.Fprintf(b, "_Nothing directly answers %q; the above is the nearest material and may not be an answer._\n",
			oneLine(p.Task))
	}
}

func (p *Pack) renderSources(b *strings.Builder) {
	if len(p.Sources) == 0 {
		return
	}
	p.Sources = dedup(p.Sources)
	b.WriteString("\n## Sources\n\n")
	for _, s := range p.Sources {
		fmt.Fprintf(b, "- %s\n", s)
	}
}

// renderBudget closes the pack with what it cost and what it left out. An agent
// that can see the shortfall can ask for a bigger budget; one that cannot will
// simply assume it received everything.
//
// It reports two numbers, not one. Spend against the limit tells an agent
// whether asking for more budget would help; the total is what the pack
// actually costs on the wire, headings and this footer included, and is
// reported separately rather than folded in so the limit-vs-spend comparison
// upstream still means what it says.
func (p *Pack) renderBudget(b *strings.Builder) {
	var fb strings.Builder
	fmt.Fprintf(&fb, "\n---\n_Context budget: ~%d of %d tokens", p.Budget.Spent, p.Budget.Limit)
	var parts []string
	for _, l := range p.Budget.By {
		if l.Tokens > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", l.Section, l.Tokens))
		}
	}
	if len(parts) > 0 {
		fmt.Fprintf(&fb, " (%s)", strings.Join(parts, ", "))
	}
	fb.WriteString("._\n")

	if len(p.Excluded) > 0 {
		p.Excluded = dedup(p.Excluded)
		fb.WriteString("\n_Left out for space (a larger budget brings them in):_\n")
		for _, e := range p.Excluded {
			fmt.Fprintf(&fb, "- %s\n", e)
		}
	}

	// Per call, and with how it was measured beside it: a saving with its
	// method in a footnote reads as a claim about the user's bill, which Logos
	// cannot see.
	if p.Budget.Candidates > p.Budget.Spent {
		fmt.Fprintf(&fb, "_The budget left out ~%d tokens of candidates (not your API usage)._\n",
			p.Budget.Candidates-p.Budget.Spent)
	}

	// The footer's own text is overhead too — measured once, here, rather than
	// chased recursively: its size does not depend on the number it reports.
	p.Budget.Overhead += estimate(fb.String())
	total := p.Budget.Spent + p.Budget.Overhead
	fmt.Fprintf(&fb, "_Actual size of this message: ~%d tokens._\n", total)

	b.WriteString(fb.String())
}

func (p *Pack) noteDropped(section string, n int) {
	if n > 0 {
		p.Excluded = append(p.Excluded, fmt.Sprintf("%d more %s (budget)", n, section))
	}
}

// list writes a labelled group of single-value fields — decisions, dead ends,
// open questions.
func list(b *strings.Builder, heading string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "**%s:**\n", heading)
	for _, it := range items {
		// inline, not TrimSpace: these are single-value fields, and a newline
		// inside one is how payload forges a heading. See untrusted.go.
		fmt.Fprintf(b, "- %s\n", inline(it))
	}
	b.WriteString("\n")
}

// failures renders the ruled-out approaches, unpacking the ones that were
// recorded with the typed vocabulary. The scope a ruling carries is what tells
// the reader whether it applies to them at all — a dead end at the environment
// layer is about the toolchain that hit it, not about this codebase — and until
// now that vocabulary only ever reached before_you_try, so a handoff to another
// tool delivered either the raw pipe-separated source text or a ruling nobody
// could place. A free-prose entry still reads exactly as it did.
//
// A ruling whose named files changed since it was recorded keeps its line and
// gains a second one saying so (see Pack.RulingDrift).
func failures(b *strings.Builder, heading string, items []string, p *Pack) {
	drift, sources := p.RulingDrift, p.RulingSources
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "**%s:**\n", heading)
	for _, it := range items {
		r := deadend.ParseRecord(it)
		if !r.Typed() {
			fmt.Fprintf(b, "- %s\n", inline(it+p.disputed(session.KindDeadEnd, it)))
			driftLine(b, drift[normalizeKey(it)])
			sourceLine(b, sources[normalizeKey(it)])
			continue
		}
		fmt.Fprintf(b, "- %s", inline(r.Route))
		if r.Observation != "" {
			fmt.Fprintf(b, " — %s", inline(r.Observation))
		}
		if tags := deadend.Tags(r); tags != "" {
			fmt.Fprintf(b, " · %s", inline(tags))
		}
		if r.Alternative != "" {
			fmt.Fprintf(b, " — try instead: %s", inline(r.Alternative))
		}
		b.WriteString(inline(p.disputed(session.KindDeadEnd, it)) + "\n")
		driftLine(b, drift[normalizeKey(it)])
		sourceLine(b, sources[normalizeKey(it)])
	}
	b.WriteString("\n")
}

// sourceLine prints a ruling's pointer to its transcript turns. Built from
// frontmatter numbers and a slug that SourcePointer already flattened, and
// drawn here so it is never part of what a checkpoint stores.
func sourceLine(b *strings.Builder, ptr string) {
	if ptr != "" {
		fmt.Fprintf(b, "  %s\n", ptr)
	}
}

func driftLine(b *strings.Builder, d *gitstate.Drift) {
	if d != nil {
		// The paths in the note were read out of vault text.
		fmt.Fprintf(b, "  ⚠ %s\n", inline(d.Note()))
	}
}

func dedup(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// staleAfterDays is when context stops being reported as simply current.
//
// A week is short enough to catch a moving schedule and long enough that
// ordinary week-to-week work is not constantly hedged. It is a heuristic and it
// is deliberately conservative: the cost of an unnecessary caveat is a clause,
// and the cost of a missing one is an agent acting on a fortnight-old plan.
const staleAfterDays = 7

// shortDate renders a recorded-at date, or "" when there is none. Always with
// the year: a bare "27 Jul" is ambiguous on any vault old enough to matter, and
// the two characters saved are not worth the class of mistake they buy.
func shortDate(ts int64) string {
	if ts <= 0 {
		return ""
	}
	return time.Unix(ts, 0).Format("2 Jan 2006")
}

func daysOld(ts int64) int {
	if ts == 0 {
		return 0
	}
	return int(time.Since(time.Unix(ts, 0)).Hours() / 24)
}

// humanAge spells the age out. project.Age renders "13d ago", which is right
// for a dense listing and wrong in a sentence warning someone that what they
// are reading has gone off.
func humanAge(ts int64) string {
	switch d := daysOld(ts); {
	case ts == 0:
		return ""
	case d <= 0:
		return "written today"
	case d == 1:
		return "1 day old"
	default:
		return fmt.Sprintf("%d days old", d)
	}
}

// flatten collapses whitespace without shortening. Use it wherever the content
// is something someone wrote on purpose.
func flatten(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

// oneLine flattens and clips. Use it for labels and summaries — titles,
// headings, list entries whose job is to be scannable — never for findings.
func oneLine(s string) string {
	s = flatten(s)
	if utf8.RuneCountInString(s) > 160 {
		// By characters: a byte cut split a non-Latin name mid-character (#177).
		s = text.Ellipsize(s, 160)
	}
	return s
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func clip(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
