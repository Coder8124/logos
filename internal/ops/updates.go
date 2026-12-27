package ops

import (
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Coder8124/logos/internal/entries"
	"github.com/Coder8124/logos/internal/gitstate"
	"github.com/Coder8124/logos/internal/session"
	"github.com/Coder8124/logos/internal/text"
)

const (
	// offeredText is how much of an entry a save reply quotes: enough to know
	// which one it is.
	offeredText = 140
	// hintCommits caps the commit subjects read as hints, so a branch switch
	// between two checkpoints does not offer entries for its whole history.
	hintCommits = 30
	hintTimeout = 2 * time.Second
)

// UpdatesReceipt is what a save reply says about earlier entries: what became
// of the checkpoint's updates, which of its entries are disputed, and, when
// offer is set, the few earlier entries this session may have changed. field is
// how the front end spells the updates field. earlier is the project's history
// before this checkpoint, newest first.
//
// Call it once the checkpoint is on disk: the updates are read back from there.
func UpdatesReceipt(db *sql.DB, vaultDir string, c session.Checkpoint, earlier []session.Checkpoint, offer bool, field string) []string {
	st, err := entries.Standings(db, vaultDir, c.Project)
	if err != nil {
		return []string{fmt.Sprintf("The checkpoint is saved, but where earlier entries stand could not be worked out: %v.", err)}
	}
	var out, done, suggested []string
	failed := map[string]bool{}
	for _, o := range st.Outcomes(c.Slug) {
		switch {
		case o.Entry == nil:
			out = append(out, fmt.Sprintf("Update not applied, the rest is saved: %q — %s.", text.Ellipsize(o.Line, offeredText), o.Problem))
		case o.Problem != "":
			failed[o.Entry.ID] = true
			out = append(out, fmt.Sprintf("%s was not changed: %s. Both are shown as disputed; ask the user, who can keep or close it in `logos review --old`.", o.Entry.ID, o.Problem))
		default:
			u, err := session.ParseUpdate(o.Line)
			if err == nil && u.Suggests() {
				suggested = append(suggested, o.Entry.ID)
				continue
			}
			done = append(done, o.Entry.ID+" "+became(o.Line))
		}
	}
	if len(done) > 0 {
		out = append([]string{fmt.Sprintf("Updated %d earlier %s: %s.", len(done), plural(len(done), "entry", "entries"), strings.Join(done, ", "))}, out...)
	}
	if len(suggested) > 0 {
		out = append(out, fmt.Sprintf("Suggested an answer about %d earlier %s (%s); nothing changed. The user decides in `logos review --old`.",
			len(suggested), plural(len(suggested), "entry", "entries"), strings.Join(suggested, ", ")))
	}
	for _, s := range st.All() {
		if s.Status == session.StatusDisputed && !failed[s.ID] && !failed[s.Other] && s.Slugs[len(s.Slugs)-1] == c.Slug {
			out = append(out, fmt.Sprintf("%s is disputed: %s. It stays in view until a session closes or replaces one side, or the user answers in `logos review --old`.", s.ID, st.Note(s)))
		}
	}
	// A checkpoint that only answers an offer is not met with another.
	if !offer || c.OnlyUpdates() {
		return out
	}
	if asks := entries.Offer(st, c, commitsSince(earlier, c)); len(asks) > 0 {
		var b strings.Builder
		fmt.Fprintf(&b, "%d earlier %s may be settled or changed by this session. If you know, checkpoint again with only %s: \"confirm <id>\", \"replace <id>: <new wording>\" or \"close <id>: <reason>\"; leave out any you are unsure of.",
			len(asks), plural(len(asks), "entry", "entries"), field)
		for _, s := range asks {
			fmt.Fprintf(&b, "\n- %s (%s) %q", s.ID, s.Ref.Kind, text.Ellipsize(s.Text, offeredText))
		}
		out = append(out, b.String())
	}
	return out
}

// became is what an applied update did, from the line that asked for it.
func became(line string) string {
	u, err := session.ParseUpdate(line)
	if err != nil {
		return "changed"
	}
	return map[string]string{"confirm": "confirmed", "replace": "replaced", "close": "closed"}[u.Verb]
}

var commitID = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// commitsSince is the subjects of what was committed between the previous
// checkpoint and this one. Hints only, so anything that stops git answering
// means no hints, not a failed save. The commit ids come out of vault files,
// so they are checked before git sees one as an argument.
func commitsSince(earlier []session.Checkpoint, c session.Checkpoint) []string {
	if len(earlier) == 0 {
		return nil
	}
	from, to := earlier[0].Git.Commit, c.Git.Commit
	if from == to || !commitID.MatchString(from) || !commitID.MatchString(to) {
		return nil
	}
	dir, err := os.Getwd() // where Commit read c.Git
	if err != nil {
		return nil
	}
	out, err := gitstate.SafeGit(dir, hintTimeout, "log", "--no-merges", "--format=%s", fmt.Sprintf("-n%d", hintCommits), from+".."+to, "--")
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(out), "\n")
}
