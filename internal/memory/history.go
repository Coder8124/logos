package memory

import (
	"database/sql"
	"fmt"
	"os"
	"sync"
	"time"
)

// The memory timeline — git history for what the assistant knows. Every change
// to the store leaves a line here: when a fact was first learned, each time it
// was corroborated, when a newer fact superseded it, when duplicates merged, and
// when something was forgotten. Unlike the memories table (which holds current
// truth), this log is append-only and never rewritten, so you can always answer
// "when did it start believing this, and why does it believe it now?".

// Event names for the log. Kept as plain strings so the log stays readable and
// new event types never require a migration.
const (
	EvCreated     = "created"     // a new memory was stored
	EvReinforced  = "reinforced"  // a re-statement corroborated an existing memory
	EvSuperseded  = "superseded"  // a newer memory replaced this one (ref_id is the newer)
	EvMerged      = "merged"      // a duplicate was folded into this one (ref_id is the dropped)
	EvForgotten   = "forgotten"   // the memory was deleted
	EvUpdated     = "updated"     // an attribute (confidence, project, salience) changed
	EvQuarantined = "quarantined" // a machine proposed this and it is waiting for review
	EvAccepted    = "accepted"    // a quarantined memory was reviewed and released into active memory
	EvRejected    = "rejected"    // a quarantined memory was reviewed and discarded
	// EvAutoAccepted is the review switch accepting a memory with nobody
	// watching, kept apart from EvAccepted so "since your last review" means
	// since a person last looked, not since the switch last ran.
	EvAutoAccepted = "auto-accepted"
	// EvUnaccepted is `logos review --undo-auto` putting one back in the queue.
	EvUnaccepted = "returned-to-review"
)

// LogEntry is one line of the timeline.
type LogEntry struct {
	ID     int64  `json:"id"`
	TS     int64  `json:"ts"`
	MemID  int64  `json:"mem_id"`
	Event  string `json:"event"`
	Detail string `json:"detail"`
	RefID  int64  `json:"ref_id"`
	// Project is the memory's project as it stood when the event happened,
	// which is not always its project now — a memory can be re-scoped, and the
	// timeline of a project should show what was true at the time rather than
	// retroactively rewriting itself.
	Project string `json:"project,omitempty"`
}

// nextID picks an id no memory has ever held.
//
// SQLite's default rowid is max(id) + 1, which means an id is handed straight
// back out the moment the row holding it is deleted. That is fine for a table
// and wrong for this one, because memory_log outlives the row: forget #7, store
// something unrelated, and it is also #7 — so `logos memory history 7` prints
// one timeline in which a fact was created, forgotten, and then created again
// as a completely different fact. The two lifecycles are indistinguishable, and
// the reading a person naturally takes from it — that the assistant changed its
// mind about one thing — is false.
//
// The obvious fix is AUTOINCREMENT, which would require rebuilding the table on
// every vault that already exists. This gets the same guarantee from data
// already on disk: the audit log records every id ever created, so the high
// water mark is derivable rather than stored. It needs no migration and repairs
// itself on an existing vault at the next write.
//
// The log is durable in memories/log.md, so a rebuilt index does not start
// from 1 — but the table only learns the log's ids when ImportLog runs, and a
// store can happen before that: earlier in the same rebuild, or from any
// command run on a cache nobody has reindexed. So the file's high water mark
// counts too. It is read once per database: every id issued after that goes
// through the table, which the max already covers.
func nextID(db *sql.DB) int64 {
	var live, ever sql.NullInt64
	db.QueryRow("SELECT MAX(id) FROM memories").Scan(&live)
	db.QueryRow("SELECT MAX(mem_id) FROM memory_log").Scan(&ever)
	high := max(live.Int64, ever.Int64, loggedHigh(db))
	return high + 1
}

var (
	loggedMu    sync.Mutex
	loggedMarks = map[*sql.DB]int64{}
)

// loggedHigh is the highest memory id memories/log.md has ever recorded, or 0
// for an unbound store or a vault with no log yet.
func loggedHigh(db *sql.DB) int64 {
	dir := vaultFor(db)
	if dir == "" {
		return 0
	}
	loggedMu.Lock()
	defer loggedMu.Unlock()
	if h, ok := loggedMarks[db]; ok {
		return h
	}
	raw, err := os.ReadFile(logPath(dir))
	if err != nil && !os.IsNotExist(err) {
		// Not cached: an unreadable log is a reason to fall back to the table
		// for this write, not to stop consulting the file for the whole run.
		return 0
	}
	var h int64
	for _, e := range parseLog(string(raw)) {
		h = max(h, e.MemID)
	}
	loggedMarks[db] = h
	return h
}

// forgetLoggedHigh drops the cached mark, so a store rebound to another vault
// reads that vault's log rather than the last one's.
func forgetLoggedHigh(db *sql.DB) {
	loggedMu.Lock()
	defer loggedMu.Unlock()
	delete(loggedMarks, db)
}

// logEvent appends one line. It is a bare INSERT with no open cursor, safe to
// call from anywhere including right after a mutation — never from inside an
// open rows loop (the single-connection pool would deadlock).
func logEvent(db *sql.DB, memID int64, event, detail string, refID int64) {
	var project string
	db.QueryRow("SELECT project FROM memories WHERE id = ?", memID).Scan(&project)
	logEventIn(db, memID, event, detail, refID, project)
}

// logEventIn is logEvent for a caller that already knows the project, which in
// practice means Forget: the row is deleted before the event is written, so by
// the time logEvent would look the project up there is nothing to look up. The
// project has to be carried in from the snapshot the caller took beforehand.
func logEventIn(db *sql.DB, memID int64, event, detail string, refID int64, project string) {
	ts := time.Now().Unix()
	_, err := db.Exec(`INSERT INTO memory_log (ts, mem_id, event, detail, ref_id, project) VALUES (?,?,?,?,?,?)`,
		ts, memID, event, detail, refID, project)
	if err == nil {
		// The vault second, the index first — the reverse of invariant 2 on
		// purpose. This is the one table whose row is written from a dozen call
		// sites mid-mutation; a vault write that failed here must not abort the
		// memory change that caused it, and a line in the file with no row is
		// harmless while the reverse looks like the event never happened.
		appendLog(db, LogEntry{TS: ts, MemID: memID, Event: event, Detail: detail, RefID: refID, Project: project})
		return
	}
	// The audit log is what `why`, `memory history` and `memory_diff` read, so a
	// dropped line does not look like an error to anyone downstream — it looks
	// like the event never happened, which is the one thing a record of what
	// changed must never be able to say.
	//
	// It is still not worth failing the caller over. By the time this runs the
	// memory itself is already committed to the vault, and returning an error
	// here would report a write that did in fact succeed as a failure, which
	// costs the user a memory to protect a note about it. So: never silent,
	// never fatal. stderr is the right channel — the CLI shows it, and an MCP
	// host logs it, while stdout carries the protocol and cannot be written to.
	fmt.Fprintf(os.Stderr, "logos: the audit log dropped a %q event for memory #%d: %v\n", event, memID, err)
}

// Timeline returns the most recent log entries, newest first, up to limit
// (limit <= 0 means all).
func Timeline(db *sql.DB, limit int) ([]LogEntry, error) {
	return timeline(db, "", limit)
}

// TimelineInProject is Timeline narrowed to one project: what changed in what
// the assistant knows about *this* work, newest first.
//
// It is a separate function rather than a filter the caller applies afterwards
// because the limit has to be applied after the narrowing, not before. Asking
// for "the last 20 events in kestrel" and getting two, because the other
// eighteen of the global last-20 belonged to other projects, is the kind of
// wrong that looks like an empty project rather than a bad query.
//
// Unattributed lines — written before the log carried a project, by a memory
// since forgotten — match nothing and are simply absent. UnattributedCount
// reports how many there are so a caller can say the timeline is partial
// instead of implying it is complete.
func TimelineInProject(db *sql.DB, project string, limit int) ([]LogEntry, error) {
	return timeline(db, project, limit)
}

// UnattributedCount reports how many log lines carry no project at all. These
// are pre-migration events for memories that were forgotten before the backfill
// could reach them; they belong to some project, and there is no longer any way
// to say which. A project timeline that quietly omits them is accurate about
// what it shows and incomplete about the past, and a caller that says so is
// more trustworthy than one that does not.
func UnattributedCount(db *sql.DB) (int, error) {
	var n int
	err := db.QueryRow("SELECT COUNT(*) FROM memory_log WHERE project = ''").Scan(&n)
	return n, err
}

func timeline(db *sql.DB, project string, limit int) ([]LogEntry, error) {
	q := `SELECT id, ts, mem_id, event, detail, ref_id, project FROM memory_log`
	var args []any
	if project != "" {
		q += " WHERE project = ?"
		args = append(args, project)
	}
	q += " ORDER BY ts DESC, id DESC"
	if limit > 0 {
		q += " LIMIT " + itoa(limit)
	}
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LogEntry
	for rows.Next() {
		var e LogEntry
		if err := rows.Scan(&e.ID, &e.TS, &e.MemID, &e.Event, &e.Detail, &e.RefID, &e.Project); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// History returns the timeline for a single memory, oldest first — its whole
// life, from first learned to now.
func History(db *sql.DB, memID int64) ([]LogEntry, error) {
	rows, err := db.Query(
		`SELECT id, ts, mem_id, event, detail, ref_id, project FROM memory_log WHERE mem_id = ? OR ref_id = ? ORDER BY ts ASC, id ASC`,
		memID, memID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LogEntry
	for rows.Next() {
		var e LogEntry
		if err := rows.Scan(&e.ID, &e.TS, &e.MemID, &e.Event, &e.Detail, &e.RefID, &e.Project); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// SeenTexts is every text the timeline records a memory being stored, proposed
// or folded into another with — what Logos has met before, whatever became of
// it since. A fold too: a re-worded import is logged under its own words only
// as the reinforcement of the memory it restated, and forgetting that memory
// overrules it as much as forgetting one it created. The
// import switch skips these, so a memory the user forgot or rejected is not
// brought back by the next import. The timeline is restored from log.md, so
// this survives deleting the index.
func SeenTexts(db *sql.DB) (map[string]bool, error) {
	rows, err := db.Query(`SELECT DISTINCT detail FROM memory_log WHERE event IN (?, ?, ?)`, EvCreated, EvQuarantined, EvReinforced)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		seen[t] = true
	}
	return seen, rows.Err()
}

// DismissedTexts is every text the timeline records a person rejecting from the
// review queue or forgetting. Narrower than SeenTexts on purpose: a text met
// only as the reinforcement of a memory worded differently was not thrown out,
// and a caller that reports these as the user's rejections would say so
// falsely. Restored from log.md, like the rest of the timeline.
func DismissedTexts(db *sql.DB) (map[string]bool, error) {
	rows, err := db.Query(`SELECT DISTINCT detail FROM memory_log WHERE event IN (?, ?)`, EvRejected, EvForgotten)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out[t] = true
	}
	return out, rows.Err()
}

// AcceptedSince counts the review queue's accepts at or after since, a Unix
// time, by a person and by the review switch apart: an accept nobody watched
// is not the same evidence as one somebody read. project "" counts every scope;
// a project counts its worktrees' scopes ("brain/feature") with it, as the
// usage ledger totals them. By prefix with the slash, not LIKE, so a project
// named with _ or % matches only itself. Read from the log, which ImportLog
// rebuilds from memories/log.md, so the count survives deleting the index.
func AcceptedSince(db *sql.DB, since int64, project string) (byHand, auto int, err error) {
	rows, err := db.Query(`SELECT event, COUNT(*) FROM memory_log
		 WHERE ts >= ? AND event IN (?, ?)
		   AND (? = '' OR project = ? OR substr(project, 1, length(?) + 1) = ? || '/') GROUP BY event`,
		since, EvAccepted, EvAutoAccepted, project, project, project, project)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var ev string
		var n int
		if err := rows.Scan(&ev, &n); err != nil {
			return 0, 0, err
		}
		if ev == EvAutoAccepted {
			auto = n
		} else {
			byHand = n
		}
	}
	return byHand, auto, rows.Err()
}

// A Replaced is what became of a memory another one replaced.
type Replaced struct {
	ID       int64    // the memory at the end of however many replacements
	Accepted bool     // a person accepted one of those on the way, or the last
	Texts    []string // what each of them said, the last one too
	Proposed []bool   // whether each was put up for review, not written in as a correction is
}

// ReplacedTexts is every text in project that the timeline records as replaced,
// with what it was replaced by. From the timeline and not superseded_by: a
// replaced memory is in no file, so a rebuilt index has its log lines only, and
// a forgotten one is in neither.
func ReplacedTexts(db *sql.DB, project string) (map[string]Replaced, error) {
	rows, err := db.Query(`SELECT mem_id, event, detail, ref_id FROM memory_log
		 WHERE project = ? AND event IN (?, ?, ?, ?, ?, ?) ORDER BY ts, id`, project,
		EvSuperseded, EvAccepted, EvAutoAccepted, EvCreated, EvQuarantined, EvForgotten)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	next, accepted, last := map[int64]int64{}, map[int64]bool{}, map[string]int64{}
	said, proposed := map[int64]string{}, map[int64]bool{}
	for rows.Next() {
		var id, ref int64
		var event, text string
		if err := rows.Scan(&id, &event, &text, &ref); err != nil {
			return nil, err
		}
		said[id] = text
		switch event {
		case EvAccepted:
			accepted[id] = true
		case EvQuarantined:
			proposed[id] = true
		case EvSuperseded:
			next[id], last[text] = ref, id
		}
	}
	out := map[string]Replaced{}
	for text, id := range last {
		r := Replaced{ID: id}
		// Seen, because log.md is a file anyone can edit into a circle.
		for seen := map[int64]bool{}; next[r.ID] != 0 && !seen[r.ID]; r.ID = next[r.ID] {
			seen[r.ID] = true
			r.Accepted = r.Accepted || accepted[r.ID]
			r.Texts = append(r.Texts, said[next[r.ID]])
			r.Proposed = append(r.Proposed, proposed[next[r.ID]])
		}
		r.Accepted = r.Accepted || accepted[r.ID]
		out[text] = r
	}
	return out, rows.Err()
}
