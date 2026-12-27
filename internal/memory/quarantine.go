package memory

import (
	"database/sql"
	"fmt"
	"time"
	"unicode/utf8"
)

// Quarantine is consent before learning applied to the memory a machine writes
// on its own, rather than the memory a person types or a conversation the user
// is actually present for (see internal/consent for that half).
//
// The MCP server used to write straight to the vault: any agent that called
// `remember` mutated the user's real memory with nobody watching. That is the
// same class of problem a code review exists to catch — a change lands, and
// whether it was any good is decided after the fact instead of before. So a
// quarantined memory is a normal row in the memories table (see the
// Quarantined field on Memory) with one property: every read path that feeds
// Recall, All, or AllInProject excludes it, and Store never flushes it to the
// vault file. It exists, but nothing treats it as known until Accept says so.
//
// Deliberately a state on the existing table rather than a second table like
// rollup's proposal queue. A proposal there can be one of four structurally
// different edits to a vault note (new_note/append/new_edge/merge) — none of
// which is shaped like a memory row, so it earns its own table and payload
// type. A quarantined memory has exactly the same shape as an active one; the
// only thing that differs is a flag and what queries are willing to see. Two
// tables would mean two schemas, two dedup paths and two export paths for data
// that is one thing wearing a "pending" sign.

// Pending returns quarantined memories awaiting review, oldest first — a
// backlog should be worked in the order it arrived, not have the newest
// arrival jump the queue.
//
// It carries Agent, which the review queue needs more than active memory does:
// the question in front of a reviewer is whether to believe a proposal, and
// which agent proposed it is part of the answer.
func Pending(db *sql.DB) ([]Memory, error) {
	rows, err := db.Query(
		`SELECT id, text, kind, salience, confidence, project, source, agent, created, last_used, uses, turn, contests, commit_sha, uid
		   FROM memories WHERE quarantined = 1 AND superseded = 0 ORDER BY created ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		var m Memory
		var kind string
		if err := rows.Scan(&m.ID, &m.Text, &kind, &m.Salience, &m.Confidence, &m.Project, &m.Source, &m.Agent, &m.Created, &m.LastUsed, &m.Uses, &m.Turn, &m.Contests, &m.Commit, &m.Uid); err != nil {
			return nil, err
		}
		m.Kind = Kind(kind)
		m.Quarantined = true
		out = append(out, m)
	}
	return out, rows.Err()
}

// PendingCount is the number `logos doctor` surfaces (see internal/health).
// The whole point of quarantine is that nothing sits there unseen, and a count
// nobody ever looks at is exactly that — so this has to be cheap enough to run
// on every health check, which is why it is a COUNT rather than len(Pending()).
func PendingCount(db *sql.DB) (int, error) {
	var n int
	err := db.QueryRow("SELECT COUNT(*) FROM memories WHERE quarantined = 1 AND superseded = 0").Scan(&n)
	return n, err
}

// isQueued reports whether a memory is waiting in quarantine. A failed read
// answers false, which only costs the receipt its "still queued" wording.
func isQueued(db *sql.DB, id int64) bool {
	var q int
	return db.QueryRow("SELECT quarantined FROM memories WHERE id = ?", id).Scan(&q) == nil && q == 1
}

// Accept releases a quarantined memory into active memory: it becomes
// recallable and gets written to the vault, same as anything Store creates
// directly. Rejects an id that is not actually pending, rather than silently
// no-op-ing on a typo or a double-accept.
func Accept(db *sql.DB, id int64) error { return accept(db, id, 0) }

// AcceptAuto is Accept done by the review switch at the given time. The memory
// is marked as auto-accepted in its vault line, which is what lets a person
// list and undo what the switch did — after a rebuild as well as before one.
func AcceptAuto(db *sql.DB, id int64, at time.Time) error { return accept(db, id, at.Unix()) }

func accept(db *sql.DB, id int64, autoAt int64) error {
	var text, kind string
	var quarantined int
	if err := db.QueryRow("SELECT text, kind, quarantined FROM memories WHERE id = ?", id).Scan(&text, &kind, &quarantined); err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("no memory #%d", id)
		}
		return err
	}
	if quarantined == 0 {
		return fmt.Errorf("memory #%d is not pending review", id)
	}
	// One lock across the whole acceptance, for the reason Store gives: the row
	// stops being quarantined before the file says so, and a reconcile in that
	// window sees an active memory missing from memories/<kind>.md and forgets
	// the thing the user just accepted.
	//
	// The kind lock is taken outside the pending lock, and that order is fixed
	// everywhere the two are nested — it is what keeps two agents accepting at
	// the same moment from deadlocking against each other.
	return withKind(db, Kind(kind), func() error {
		// The queue file is rewritten below too, so its hand edits are adopted
		// first, under its lock, for the reason reconcilePendingLocked gives.
		return withPending(db, func(dir string) error {
			if _, _, err := reconcilePendingLocked(db, dir); err != nil {
				return err
			}
			res, err := db.Exec("UPDATE memories SET quarantined = 0, auto_accepted = ? WHERE id = ? AND quarantined = 1", autoAt, id)
			if err != nil {
				return err
			}
			// The id was checked before the locks; the user may since have
			// deleted its line, which rejected it. Accepting a rejection back
			// into memory would overrule them, and saying nothing would report
			// an accept that did not happen.
			if n, _ := res.RowsAffected(); n == 0 {
				return fmt.Errorf("memory #%d is not in %s — deleting its line there rejected it", id, PendingFile)
			}
			if autoAt > 0 {
				logEvent(db, id, EvAutoAccepted, text, 0)
			} else {
				logEvent(db, id, EvAccepted, text, 0)
			}
			// Now that it is active, it belongs in the vault the same as anything
			// else — this is the moment it gets its own file under memories/<kind>/
			// and moves out of the review queue. The memory's file (and the digest
			// that includes it) is written before the queue file: a crash between
			// the two leaves a proposal that is already remembered still listed as
			// pending, which a second accept resolves. The other order would drop
			// it from the queue with nothing holding it.
			if err := exportMemoryFile(db, Kind(kind), id); err != nil {
				return err
			}
			if err := flushLocked(db, Kind(kind)); err != nil {
				return err
			}
			return flushPendingLocked(db, dir)
		})
	})
}

// Reject discards a quarantined memory outright. Unlike Forget, this only
// works on something still pending: rejecting an already-active memory is not
// what this call means, and forcing the caller through Forget for that keeps
// the two operations from being silently interchangeable.
func Reject(db *sql.DB, id int64) error {
	var text string
	var quarantined int
	if err := db.QueryRow("SELECT text, quarantined FROM memories WHERE id = ?", id).Scan(&text, &quarantined); err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("no memory #%d", id)
		}
		return err
	}
	if quarantined == 0 {
		return fmt.Errorf("memory #%d is not pending review", id)
	}
	// The delete and the rewrite are one operation, under the queue's lock: the
	// rewrite regenerates the file from the queue, so a second rejection landing
	// between them would write a file that still lists this one.
	return withPending(db, func(dir string) error {
		if _, _, err := reconcilePendingLocked(db, dir); err != nil {
			return err
		}
		// Already rejected by the hand edit just adopted: the outcome the
		// caller asked for, but not something this call did, so it says so
		// rather than logging a second rejection.
		if !isQueued(db, id) {
			return fmt.Errorf("memory #%d is not in %s — deleting its line there already rejected it", id, PendingFile)
		}
		if err := rejectRow(db, id, text); err != nil {
			return err
		}
		// The rejection has to reach the queue file too. It is the only record of
		// what is pending that survives deleting the cache, so a proposal left
		// there would come back on the next `logos index` — a memory the user
		// explicitly rejected, reappearing — the same shape of loss the
		// per-memory-file guard in flushLocked exists to prevent for active
		// memories.
		return flushPendingLocked(db, dir)
	})
}

// rejectRow is Reject's row work without the file write, for the one caller
// that is already holding the queue's lock and writing the file itself.
//
// ImportPending is that caller, and it needs this rather than Reject for a
// concrete reason: Reject flushes, flushing takes the queue lock, and
// ImportPending holds it — so calling Reject from there wedges the process
// against itself on the first proposal the user deleted by hand.
func rejectRow(db *sql.DB, id int64, text string) error {
	if _, err := db.Exec("DELETE FROM memories WHERE id = ?", id); err != nil {
		return err
	}
	logEvent(db, id, EvRejected, text, 0)
	return nil
}

// AutoAccepted lists the memories the review switch accepted at or after
// since, newest first, that still carry the mark: one a person has since
// forgotten, or whose mark they deleted by hand, is no longer the switch's.
func AutoAccepted(db *sql.DB, since int64) ([]Memory, error) {
	rows, err := db.Query(
		`SELECT id, text, kind, project, agent, created, auto_accepted FROM memories
		  WHERE auto_accepted > 0 AND auto_accepted >= ? AND quarantined = 0 AND superseded = 0
		  ORDER BY auto_accepted DESC, id DESC`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		var m Memory
		var kind string
		if err := rows.Scan(&m.ID, &m.Text, &kind, &m.Project, &m.Agent, &m.Created, &m.AutoAccepted); err != nil {
			return nil, err
		}
		m.Kind = Kind(kind)
		out = append(out, m)
	}
	return out, rows.Err()
}

// AcceptedDecisions is the text of every decision promoted from project's
// checkpoints, or from one of its worktrees', that a person accepted. One the
// review switch accepted is left out: nobody has said yes to it yet, and only
// a yes makes a decision something an agent may not replace on its own.
func AcceptedDecisions(db *sql.DB, project string) ([]string, error) {
	rows, err := db.Query(
		`SELECT text FROM memories
		  WHERE source = ? AND quarantined = 0 AND superseded = 0 AND auto_accepted = 0
		    AND (project = ? OR substr(project, 1, ?) = ?)
		  ORDER BY id`, SourceCheckpoints, project, utf8.RuneCountInString(project)+1, project+"/")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// LastReview is when a person last accepted or rejected a proposal, or 0. It
// reads the memory timeline, which log.md restores after a rebuild, so "since
// your last review" survives deleting the index like the marks it counts.
func LastReview(db *sql.DB) (int64, error) {
	var ts sql.NullInt64
	err := db.QueryRow(`SELECT MAX(ts) FROM memory_log WHERE event IN (?, ?)`, EvAccepted, EvRejected).Scan(&ts)
	return ts.Int64, err
}

// UndoAuto puts a memory the review switch accepted back in the review queue.
// Back in the queue rather than rejected: the switch's mistake is to have
// decided without the user, and the undo returns the decision to them instead
// of making a second one on their behalf.
func UndoAuto(db *sql.DB, id int64) error {
	var text, kind string
	var autoAt int64
	if err := db.QueryRow("SELECT text, kind, auto_accepted FROM memories WHERE id = ? AND quarantined = 0", id).Scan(&text, &kind, &autoAt); err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("no active memory #%d", id)
		}
		return err
	}
	if autoAt == 0 {
		return fmt.Errorf("memory #%d was not accepted automatically", id)
	}
	// The lock order Accept documents, kind outside pending. Both files are
	// rewritten, the queue first: a crash between them leaves the memory in
	// both, active and queued, which the next undo or accept resolves. The
	// other order leaves it in neither, and the rebuild would lose it.
	return withKind(db, Kind(kind), func() error {
		return withPending(db, func(dir string) error {
			if _, _, err := reconcilePendingLocked(db, dir); err != nil {
				return err
			}
			// The turn goes with it: the citation is what made it eligible, and
			// a memory the user handed back must not be accepted again by the
			// very next resume. Its absence is written to the queue file, so a
			// rebuild cannot restore the eligibility either.
			res, err := db.Exec("UPDATE memories SET quarantined = 1, auto_accepted = 0, turn = '' WHERE id = ? AND quarantined = 0 AND auto_accepted > 0", id)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return fmt.Errorf("memory #%d changed in %s/%s.md before it could be returned to review", id, Dir, kind)
			}
			logEvent(db, id, EvUnaccepted, text, 0)
			if err := flushPendingLocked(db, dir); err != nil {
				return err
			}
			// Back to quarantine, so its own file under memories/<kind>/ goes
			// away the same way accepting it created one — exportMemoryFile
			// removes a quarantined row's file rather than writing it.
			if err := exportMemoryFile(db, Kind(kind), id); err != nil {
				return err
			}
			return flushLocked(db, Kind(kind))
		})
	})
}
