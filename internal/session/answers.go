package session

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Verdicts the user gives about an entry in `logos review --old`.
const (
	AnswerKept    = "kept"
	AnswerClosed  = "closed"
	AnswerSkipped = "skipped"
)

// Answer is one thing the user said about an entry. It is a line in
// reviewed.md, not in a checkpoint: no agent said it, and it outranks what
// agents say.
type Answer struct {
	Verdict string
	ID      string
	Text    string // the entry's words, for whoever reads the file
	TS      int64
}

// userSitting is the user in the fields that hold a session. It opens with a
// NUL, which no host puts in a session's name.
const userSitting = "\x00user"

var answerLine = regexp.MustCompile(`^- (\S+) (kept|closed|skipped) ([dxqp]-[0-9a-f]{6}): (.+)$`)

// parseAnswer skips a line of any other shape, as parseReview does and for its
// reason. Versions of Logos without answers skip these the same way.
func parseAnswer(line string) (Answer, bool) {
	m := answerLine.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return Answer{}, false
	}
	t, err := time.Parse(time.RFC3339, m[1])
	if err != nil {
		return Answer{}, false
	}
	return Answer{Verdict: m[2], ID: m[3], Text: m[4], TS: t.Unix()}, true
}

// Answers is what the user said about a project's entries, linked worktrees
// included, oldest first.
func Answers(vaultDir, project string) ([]Answer, error) {
	base, _, _ := strings.Cut(project, "/")
	scopes, err := WithWorktrees(vaultDir, base)
	if err != nil {
		return nil, err
	}
	var out []Answer
	for _, sc := range scopes {
		if out, err = answersIn(out, vaultDir, sc); err != nil {
			return nil, fmt.Errorf("reading %s's review answers: %w", sc, err)
		}
	}
	slices.SortStableFunc(out, func(a, b Answer) int { return cmp.Compare(a.TS, b.TS) })
	return out, nil
}

func answersIn(out []Answer, vaultDir, scope string) ([]Answer, error) {
	f, err := os.Open(reviewedPath(vaultDir, scope))
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		if a, ok := parseAnswer(sc.Text()); ok {
			out = append(out, a)
		}
	}
	return out, sc.Err()
}

// RecordAnswer writes what the user said about s to the vault and returns it.
// Never dated before what it answers: a checkpoint from a machine whose clock
// runs ahead would otherwise be replayed after the answer and undo it.
func RecordAnswer(vaultDir, project, verdict string, s *Standing) (Answer, error) {
	base, _, _ := strings.Cut(project, "/")
	a := Answer{Verdict: verdict, ID: s.ID, Text: s.Text, TS: max(time.Now().Unix(), s.Last, s.At)}
	return a, appendReview(vaultDir, base, time.Unix(a.TS, 0), verdict+" "+s.ID, s.Text)
}

// Answer applies what the user said. Kept outranks every session until the
// user says otherwise. For a question or a problem it only means "still open":
// any session may settle one, and accepting it would leave it open for good.
func (st Standings) Answer(a Answer) {
	s := st.answered(a)
	if s == nil {
		return
	}
	if a.Verdict == AnswerSkipped {
		s.Skipped = a.TS
		return
	}
	s.Suggested, s.SuggestedBy, s.SuggestedWhy = "", "", ""
	if a.Verdict == AnswerKept {
		if s.Ref.Kind == KindDecision || s.Ref.Kind == KindDeadEnd {
			s.Accepted, s.Kept = true, true
		} else if !slices.Contains(s.Held, userSitting) {
			s.Held = append(s.Held, userSitting)
		}
		s.reopen()
		return
	}
	s.Accepted, s.Kept = false, false
	s.retire(StatusClosed, Checkpoint{TS: a.TS}, userSitting, "", nil)
	// What it was disputed with has nothing left to argue with.
	for _, o := range st.order {
		if o.Status == StatusDisputed && o.Other == s.ID && o.by != userSitting {
			o.reopen()
		}
	}
}

// answered is the entry an answer names. Two entries can share an ID, and the
// words the answer carries then say which.
func (st Standings) answered(a Answer) *Standing {
	if s := st.ByID(a.ID); s != nil {
		return s
	}
	for _, s := range st.byID[a.ID] {
		if RefOf(s.Ref.Kind, a.Text) == s.Ref {
			return s
		}
	}
	return nil
}
