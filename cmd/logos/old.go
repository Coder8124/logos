package main

import (
	"bufio"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Coder8124/logos/internal/entries"
	"github.com/Coder8124/logos/internal/index"
	"github.com/Coder8124/logos/internal/ops"
	"github.com/Coder8124/logos/internal/session"
)

// `logos review --old` is where what earlier sessions recorded gets the user's
// answer. An agent only ever speaks for the entry in front of it, so what was
// written before updates existed, or never came up again, stays "not
// confirmed" for good, and two sessions that disagree wait for a third.

// oldText is how much of an entry the prompt shows: whole for nearly all, and
// a person cannot answer about words they were not shown.
const oldText = 1200

// runReviewOld is `logos review --old`: a batch of the old entries of the
// project the user stands in, or with list the same batch without the
// questions, for an agent to read.
func runReviewOld(ix *index.Index, list bool) error {
	project, _, _ := strings.Cut(projectHere(), "/")
	if project == "" {
		return fmt.Errorf("--old goes through one project's entries; run it inside the project's folder")
	}
	st, err := entries.Standings(ix.DB, ix.Vault, project)
	if err != nil {
		return err
	}
	old := entries.Old(st, time.Now())
	if len(old) == 0 {
		fmt.Printf("no old entries wait for an answer on %s\n", project)
		return nil
	}
	batch := old[:min(len(old), entries.OldBatch)]
	fmt.Printf("%d old %s on %s %s for an answer; ", len(old), plural2(len(old), "entry", "entries"), project, plural2(len(old), "waits", "wait"))
	if list {
		fmt.Printf("the first %d:\n\n", len(batch))
		for _, s := range batch {
			printOld(st, s)
		}
		fmt.Print("\nThe user answers these in `logos review --old`. An agent that knows about one can suggest an answer\n" +
			"in a checkpoint's updates, with the reason: \"suggest keep <id>: <reason>\" or \"suggest close <id>: <reason>\"\n")
		return nil
	}
	fmt.Printf("%d at a time, and none has to be answered\n", entries.OldBatch)
	fmt.Print("[k]eep: still true  [c]lose: no longer true  [s]kip  [q]uit\n\n")
	n, err := reviewOld(keyboard, st, batch, ix.Vault, project)
	fmt.Printf("%d kept, %d closed, %d skipped, %d not reached\n", n.kept, n.closed, n.skipped, len(batch)-n.kept-n.closed-n.skipped-n.settled)
	if n.settled > 0 {
		fmt.Printf("%d more settled by those answers\n", n.settled)
	}
	if left := len(entries.Old(st, time.Now())); left > 0 {
		fmt.Printf("%d still wait; `logos review --old` again goes on with them\n", left)
	}
	if n.kept+n.closed > 0 {
		fmt.Printf("each answer is a line in sessions/%s/%s, and deleting the line undoes it\n", project, session.ReviewedFile)
	}
	if n.closed > 0 {
		if perr := forgetClosed(ix.DB, ix.Vault, project); perr != nil && err == nil {
			err = perr
		}
	}
	return err
}

// forgetClosed takes a decision just closed out of project memory too, where a
// checkpoint would otherwise be the next thing to do it and recall would go on
// giving it out until then. The batch holds the linked worktrees' entries too, and
// a decision becomes a memory of the scope it was made in.
func forgetClosed(db *sql.DB, vaultDir, project string) error {
	scopes, err := session.WithWorktrees(vaultDir, project)
	var promoted ops.Promotion
	for _, sc := range scopes {
		p, perr := ops.PromoteDecisions(db, vaultDir, sc)
		promoted.Add(p)
		err = errors.Join(err, perr)
	}
	if said := ops.PromotionReceipt(promoted); said != "" {
		fmt.Println(said)
	}
	if err != nil {
		return fmt.Errorf("the answers are saved, but project memory was not brought in line with them: %w", err)
	}
	return nil
}

type oldAnswers struct{ kept, closed, skipped, settled int }

// reviewOld asks keep, close or skip of each entry. Every answer is written to
// the vault before the next question, so a person who quits halfway keeps what
// they decided, and applied to st, so closing one side of a disagreement does
// not ask about the other.
func reviewOld(in *bufio.Reader, st session.Standings, batch []*session.Standing, vaultDir, project string) (n oldAnswers, err error) {
	for i, s := range batch {
		if !slices.Contains(entries.Old(st, time.Now()), s) {
			n.settled++
			continue
		}
		fmt.Printf("[%d/%d] ", i+1, len(batch))
		printOld(st, s)
		verdict := ""
		for verdict == "" {
			// At every question: c is confirm in `logos review --stale`.
			fmt.Print("      [k]eep [c]lose [s]kip [q]uit > ")
			line, rerr := in.ReadString('\n')
			if rerr != nil {
				fmt.Println()
				return n, nil
			}
			switch strings.TrimSpace(strings.ToLower(line)) {
			case "k":
				verdict = session.AnswerKept
			case "c":
				verdict = session.AnswerClosed
			case "s", "":
				verdict = session.AnswerSkipped
			case "q":
				return n, nil
			}
		}
		a, err := session.RecordAnswer(vaultDir, project, verdict, s)
		if err != nil {
			// The person answered and the vault refused it, so the run stops
			// rather than counting an answer that was never kept.
			return n, fmt.Errorf("recording the answer to %s: %w", s.ID, err)
		}
		st.Answer(a)
		switch verdict {
		case session.AnswerKept:
			n.kept++
			fmt.Println("      ✓ kept")
		case session.AnswerClosed:
			n.closed++
			fmt.Println("      ✗ closed — left out of what later sessions are given")
		default:
			n.skipped++
			fmt.Println("      · skipped, asked again after the others")
		}
		fmt.Println()
	}
	return n, nil
}

// printOld shows one entry: all of it was written by an agent, so all of it is
// flattened to one line and stripped of what a terminal would act on.
func printOld(st session.Standings, s *session.Standing) {
	fmt.Printf("%s (%s, last recorded %s) %s\n", s.ID, s.Ref.Kind, time.Unix(s.Last, 0).Local().Format("2 Jan 2006"), terminalSafe(s.Text, oldText))
	if note := st.Note(s); note != "" {
		fmt.Printf("        ⚠ %s\n", terminalSafe(note, oldText))
	}
	if s.Suggested != "" {
		who := s.SuggestedBy
		if who == "" {
			who = "an agent"
		}
		fmt.Printf("        %s suggests %s: %s\n", terminalSafe(who, 40), s.Suggested, terminalSafe(s.SuggestedWhy, oldText))
	}
}
