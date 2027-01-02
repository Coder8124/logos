package contextpack

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Coder8124/logos/internal/entries"
	"github.com/Coder8124/logos/internal/index"
	"github.com/Coder8124/logos/internal/provider"
	"github.com/Coder8124/logos/internal/session"
)

// secEntries has no share. A handful of one-line matches is charged off the
// top and the shares divide what is left, so a pack that found none spends
// exactly what it did before entries existed.
const secEntries = "recorded matches"

// entriesPart is the most of a budget the matches may take, as a divisor.
const entriesPart = 4

// questionWords is how long a task can run and still be only a question. A
// paragraph that ends in one is work being described, and the agent doing that
// work needs the stopping place.
const questionWords = 30

var (
	asksFor = regexp.MustCompile(`(?i)^(can|could|would|will)\s+you\b`)
	// asks wants a verb after when and where, which as often open a condition:
	// "When sessions are empty, show an error" is work, and read as a question
	// it lost its stopping place. Only a phrase saying where to look may come
	// between them, as in "where in the code is the token checked".
	asks = regexp.MustCompile(`(?i)^(what|what's|why|how|who|which|did|does|(when|where|(when|where)\s+exactly|where\s+else|where\s+(in|on|inside|within|under)(\s+\w+){1,3})('s|’s|\s+(did|do|does|is|are|am|was|were|will|would|should|shall|can|could|may|might|has|have|had)))\b`)
	// condition is that phrase opening a condition after all: "Where on mobile
	// the page is blank, show the logo". A comma before "and why" only adds to a
	// question, unless another comma shows the condition was still going.
	condition = regexp.MustCompile(`(?i)^where\s+(in|on|inside|within|under)\b[^,]*,\s*(.*)`)
	addsTo    = regexp.MustCompile(`(?i)^(and|or|but|if|what|why|how|who|which|when|where)\b[^,]*$`)
	howTo     = regexp.MustCompile(`(?i)^how\s+to\b`)
	// position is a question whose answer is the checkpoint itself. "Where do we
	// start" is one only when it ends there: "start the server" is the code's.
	position = regexp.MustCompile(`(?i)\b(where\s+(exactly\s+)?((are|were|was|is)\s+(we|i|you|it|things|the\s+(last|previous))|(did|do|does)\s+(we|i|you|it|things)\s+((last|just|actually)\s+)?(stop|leave|get|end|finish|pause|stand))|(left|leave)\s+off|stopped|working\s+on|next\s+steps?|what'?s\s+next|do\s+next|status|progress|pick\s+(it\s+|this\s+)?up|catch\s+(me\s+)?up|(last|previous)\s+(session|agent|checkpoint))\b|\bwhere\s+(did|do|does)\s+(we|i|you)\s+(start|begin|resume|continue|go)(\s+from(\s+here)?)?\W*$`)
	// carryOn is the wording of a plain resume, whose remainder is the project.
	carryOn = regexp.MustCompile(`(?i)^(resume|continue|carry\s+on|pick\s+up)(\s+(the|this|my))?(\s+(work|working|project))?(\s+(on|with|in))?(\s+(the|this))?\s*`)
)

// isQuestion is whether a task asks something rather than describing work.
// "Can you fix the login page?" is work, whatever it ends in.
func isQuestion(task string) bool {
	t := strings.TrimSpace(task)
	if t == "" || len(strings.Fields(t)) > questionWords || asksFor.MatchString(t) || howTo.MatchString(t) {
		return false
	}
	if m := condition.FindStringSubmatch(t); m != nil && !addsTo.MatchString(m[2]) {
		return strings.HasSuffix(t, "?")
	}
	return strings.HasSuffix(t, "?") || asks.MatchString(t)
}

// asksPosition is a question the checkpoint answers. A search on its wording
// finds whichever old entries happen to say "leave" or "next".
func asksPosition(task string) bool {
	return isQuestion(task) && position.MatchString(task)
}

// onlyResumes is whether a task names nothing but the project to carry on
// with. Searching for that would match every entry that says "work".
func onlyResumes(task, project string) bool {
	rest := strings.TrimSpace(task)
	if m := carryOn.FindString(rest); m != "" {
		rest = rest[len(m):]
	}
	rest = strings.Trim(rest, " .!`'\"")
	return rest == "" || strings.EqualFold(rest, "project") || strings.EqualFold(rest, project)
}

// findEntries looks through everything the project's checkpoints recorded for
// the few lines that bear on the task. The checkpoint below them is where the
// work stopped; these are what it learned, however long ago.
//
// Runs after applyWindow, whose verdict it needs. A period the task named
// narrows the entries too. A guessed one does not: it is a bet about how much
// recent work to show, and a decision asked about by subject is wanted at any
// age.
func (p *Pack) findEntries(ix *index.Index, embed *provider.Provider, model string, req Request) {
	if !req.Entries || p.scope() == "" || ix.Vault == "" || onlyResumes(req.Task, p.scope()) || asksPosition(req.Task) {
		return
	}
	opt := entries.Options{Project: p.scope(), DB: ix.DB}
	if req.Dir != "" {
		opt.Keep = func(all []session.Checkpoint) []session.Checkpoint {
			kept, _ := sameRepository(all, req.Dir)
			return kept
		}
	}
	all, unread, err := entries.Collect(ix.Vault, opt)
	if err != nil {
		p.EntriesErr = err
		return
	}
	for _, f := range unread {
		if !slices.Contains(p.Unread, f) { // those are reported by renderUnread
			p.EntriesUnread = append(p.EntriesUnread, f)
		}
	}
	named := p.Window != nil && !p.WindowInferred
	from := all
	if named {
		from = nil
		for _, e := range all {
			if p.Window.Contains(e.When) {
				from = append(from, e)
			}
		}
	}
	p.Entries, p.EntriesModelErr = entries.Find(ix.DB, embed, model, from, req.Task, 0)
	p.EntriesInWindow = named && len(p.Entries) > 0
	if p.WindowEmpty && len(p.Entries) == 0 {
		// The filter stood down for the rest of the pack, and does here too.
		p.Entries, p.EntriesModelErr = entries.Find(ix.DB, embed, model, all, req.Task, 0)
	}
	entries.MarkDrift(p.Entries, req.Dir)
	p.EntriesNone = len(all) > 0 && len(p.Entries) == 0
	p.AnswerOnly = len(p.Entries) > 0 && !named && isQuestion(req.Task)
}

// spendEntries charges the matches before anything else and shrinks the budget
// the other sections share by what they cost.
func (p *Pack) spendEntries(sp *spender) []string {
	if len(p.Entries) == 0 {
		return nil
	}
	var kept []string
	used, full := 0, false
	for _, e := range p.Entries {
		line := e.Line(p.scope(), entries.LineCap)
		cost := estimate(line)
		sp.offered += cost
		// The first is always kept: one long answer beats none. After that the
		// best ones win, so a line that does not fit ends the list rather than
		// letting a weaker one past it.
		if full = full || (len(kept) > 0 && used+cost > p.Budget.Limit/entriesPart); full {
			continue
		}
		kept = append(kept, line)
		used += cost
		if !slices.Contains(p.Sources, e.Source) {
			p.Sources = append(p.Sources, e.Source)
		}
	}
	sp.spent += used
	sp.limit = max(0, sp.limit-used)
	sp.lines = append(sp.lines, Line{Section: secEntries, Tokens: used, Items: len(kept), Dropped: len(p.Entries) - len(kept)})
	p.noteDropped(secEntries, len(p.Entries)-len(kept))
	return kept
}

// renderEntries leads the pack with the matches. What goes above their heading
// is only lines written here, as everything above the first heading must be.
func (p *Pack) renderEntries(b *strings.Builder, kept []string) {
	if p.EntriesErr != nil {
		fmt.Fprintf(b, "\n_Recorded decisions, dead ends and open questions could not be searched: %s_\n", inline(p.EntriesErr.Error()))
	}
	if p.EntriesModelErr != nil {
		fmt.Fprintf(b, "\n_Recorded decisions, dead ends and open questions were searched by keyword only: %s_\n", inline(p.EntriesModelErr.Error()))
	}
	// Only for a question, and only when renderGaps will not say it: that
	// stays quiet above a checkpoint, and the checkpoint would read as the
	// answer.
	if p.EntriesNone && p.Checkpoint != nil && isQuestion(p.Task) {
		in := ""
		if p.Window != nil && !p.WindowInferred && !p.WindowEmpty {
			in = " from " + p.Window.String()
		}
		fmt.Fprintf(b, "\n_No recorded decision, dead end, open question or problem%s matches this question. What follows is where work stands, not an answer._\n", in)
	}
	// Only where the search is the answer; above a checkpoint an old damaged
	// file changes nothing.
	if n := len(p.EntriesUnread); n > 0 && (p.AnswerOnly || p.EntriesNone) {
		fmt.Fprintf(b, "\n_%d older checkpoint %s could not be read, so nothing in %s was searched. Open or delete: %s_\n",
			n, plural(n, "file", "files"), plural(n, "it", "them"), inline(strings.Join(p.EntriesUnread, ", ")))
	}
	if left := p.leftOut(); left != "" {
		fmt.Fprintf(b, "\n_This is a question, so %s left out. `resume` has it._\n", left)
	}
	if len(kept) == 0 {
		return
	}
	b.WriteString("\n## Recorded matches\n\n")
	if p.Window != nil && p.WindowInferred {
		b.WriteString("_From the project's whole history, not only the period above._\n\n")
	}
	b.WriteString(strings.Join(kept, "\n") + "\n")
}

// leftOut names what AnswerOnly dropped, or "" when it dropped nothing.
func (p *Pack) leftOut() string {
	if !p.AnswerOnly {
		return ""
	}
	var what []string
	if p.Checkpoint != nil {
		what = append(what, "the last checkpoint")
	}
	if len(p.Working) > 0 {
		what = append(what, "the uncommitted notes")
	}
	if p.Project != nil {
		what = append(what, "the project summary")
	}
	switch len(what) {
	case 0:
		return ""
	case 1:
		return what[0] + " is"
	}
	return strings.Join(what[:len(what)-1], ", ") + " and " + what[len(what)-1] + " are"
}
