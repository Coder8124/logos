// Package memory is the assistant's persistent memory.
//
// The vault holds what you write down; this holds what the assistant *learns*
// about you across conversations — your preferences, the people you work with,
// standing context and priorities — the things a good human assistant just
// knows and a stateless one forgets the moment a session ends. Memories are
// embedded and recalled semantically, so the relevant ones surface into a later
// conversation without you repeating yourself. That continuity is what turns a
// chatbot into a second brain.
package memory

import (
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"github.com/Coder8124/logos/internal/gitstate"
	"github.com/Coder8124/logos/internal/provider"
	"github.com/Coder8124/logos/internal/secret"
	"github.com/Coder8124/logos/internal/textmatch"
	"github.com/Coder8124/logos/internal/vault"
)

// Kind categorises a memory so it can be weighted and surfaced appropriately.
type Kind string

const (
	// Preference: how the user likes things done ("prefers short emails",
	// "no meetings before 10am"). The heart of the "emotional intelligence" a
	// secretary is expected to have.
	Preference Kind = "preference"
	// Person: a relationship fact ("Sarah is the CFO", "Alex is sensitive
	// about deadlines").
	Person Kind = "person"
	// Fact: a durable fact about the user or their work.
	Fact Kind = "fact"
	// Context: standing situational context ("launching in Q4", "hiring two
	// engineers") — what lets the assistant anticipate.
	Context Kind = "context"
	// Procedure: how to do something in this codebase, with a trap — what
	// goes wrong if you don't. The mirror of a recorded dead end: negative
	// knowledge stops an agent repeating a mistake, this stops it repeating
	// the discovery that the mistake was avoidable. Never surfaced by
	// ordinary recall or in a context pack (see recallScoped, Pinned) — its
	// only reader is before_you_try, via RecallProcedures. See
	// internal/procedure for the record shape and retrieval ranking.
	Procedure Kind = "procedure"
)

// Memory is one remembered thing.
type Memory struct {
	ID int64 `json:"id"`
	// Uid is a content-derived id — sha256(kind + normalized text + the
	// repository's normalized remote), truncated to uidLen hex characters —
	// computed once, by computeUID, the first time this memory is stored, and
	// never recomputed after. ID is an autoincrement counter, local to one
	// vault's SQLite cache and reused once a row is deleted; Uid is what lets
	// the same fact, written independently on two machines, be recognised as
	// the same memory once 0.6.0 merges vaults across users. A hand edit to
	// text, confidence or salience must not change it — see upsert, which
	// never writes this column on an UPDATE.
	Uid      string  `json:"uid,omitempty"`
	Text     string  `json:"text"`
	Kind     Kind    `json:"kind"`
	Salience float64 `json:"salience"` // 0..1, how much it matters
	// Confidence is how sure we are the fact is true and current, as distinct
	// from salience (how much it matters). A preference you stated by hand is
	// near-certain; one the model inferred from a passing remark is not.
	// Corroboration raises it; being superseded or going stale lowers it.
	Confidence float64 `json:"confidence"` // 0..1
	// Project scopes a memory to one piece of work, so an assistant helping with
	// ÉlyséeBot recalls ÉlyséeBot's context and not the whole life. Empty means
	// global — it applies everywhere.
	Project string `json:"project,omitempty"`
	Source  string `json:"source"` // where it was learned (conversation, manual, mcp)
	// Agent names which coding agent learned this — "claude-code", "cursor",
	// "codex" — when the MCP host said so at handshake. Empty means either the
	// fact predates this field or arrived somewhere that isn't one agent among
	// several (the CLI, a dream pass). Never asked of the model: see
	// internal/mcpserver's clientInfoFromInitialize, which is the only writer.
	Agent        string `json:"agent,omitempty"`
	Created      int64  `json:"created"`
	LastUsed     int64  `json:"last_used"`
	Uses         int    `json:"uses"`
	SupersededBy int64  `json:"superseded_by,omitempty"` // id of the memory that replaced this one
	// Supersedes is the opposite direction from SupersededBy, and the one that
	// has to survive a wipe: SupersededBy is this row's own id-based pointer,
	// set on the OLD memory by carryLocked, and never written to the vault —
	// it dies with the index, which is fine, because the superseded row's file
	// is deleted too (see removeMemoryFile) and nothing recreates either on
	// reimport. Supersedes is the NEW memory's forward link, written here as
	// the old memory's content-derived Uid rather than its numeric id, so a
	// reader of this memory's own per-memory file can say what it replaced
	// without the database at all. Set once by Correct, at creation, exactly
	// like Uid itself.
	Supersedes string `json:"supersedes,omitempty"`
	// Quarantined means a machine proposed this and nobody has looked at it yet.
	// A quarantined memory is a real row — same table, same shape — it is just
	// invisible to Recall/All until a human accepts it. See quarantine.go.
	Quarantined bool `json:"quarantined,omitempty"`
	// ReviewIfContested queues this memory only when it contradicts something
	// already stored, instead of queueing it unconditionally. Set on the way
	// in; Quarantined is the answer on the way out. See contestedMemory.
	ReviewIfContested bool `json:"-"`
	// Reinstate stores this memory even when the same words were stored before
	// and replaced since. Without it they count as already known, which is right
	// for an import: running one again must not bring back what was corrected.
	Reinstate bool `json:"-"`
	// Turn cites the transcript turn a queued proposal was made in, as TurnRef
	// writes it. Contests is the memory it contradicted when it queued. Both
	// are what the review switch decides by (see internal/ops/autoreview.go),
	// and both are written into the queue file, because a decision the index
	// alone remembered would be forgotten by the rebuild that follows.
	Turn     string `json:"turn,omitempty"`
	Contests int64  `json:"contests,omitempty"`
	// AutoAccepted is when the review switch accepted this memory, or 0 when a
	// person did or nobody had to. Written into the memory's vault line, so
	// `logos review --undo-auto` still finds it after the index is deleted.
	AutoAccepted int64   `json:"auto_accepted,omitempty"`
	Score        float64 `json:"score"` // set on recall: relevance to the query
	// Pin overrides ranking entirely: PinAlways forces inclusion in a context
	// pack regardless of relevance score, PinNever removes a memory from
	// recall while leaving it on record. See PinAlways and PinNever.
	Pin int `json:"pin,omitempty"`
	// Commit is the repository's HEAD where the memory was written, when it
	// was written inside the repository its project is. A procedure's trap and
	// a decision's reason are about the code as it was then; recall measures
	// the files the text names against this, the way a checkpoint's rulings
	// are measured against the checkpoint's commit. Empty for every memory
	// written before it existed and for one written outside a repository —
	// neither is ever flagged.
	Commit string `json:"commit,omitempty"`
	// Remote is the repository's normalized origin URL (see
	// gitstate.NormalizeRemote), set by ops.Anchor from Dir before Store is
	// called. It exists only to seed Uid at creation — not persisted to the
	// vault or the index, and never read back once Uid is set. A memory
	// written outside a repository, or one whose caller never resolved a
	// Dir, leaves this "", which computeUID treats as the explicit no-remote
	// case rather than a repository that happens to have an empty identity.
	Remote string `json:"-"`
	// Drift is set on the way out, by MarkDrift, when files the memory names
	// have changed since Commit. A reason to say so, never to drop it.
	Drift *gitstate.Drift `json:"drift,omitempty"`
	vec   []byte          // embedding, loaded only for consolidation; not serialised
}

// Pin states. PinNone is the default: ranked normally, neither forced in nor
// held out. Deliberately two states rather than a bool, because "always show
// me this" and "never show me this" are different user intents, not opposites
// of the same one — a memory can need overriding in either direction, and a
// single flag can only say one of them.
const (
	PinNone   = 0 // ranked normally
	PinAlways = 1 // always included in a context pack, budget permitting — see spendMemories
	PinNever  = 2 // excluded from recall entirely; still on record, still listed by All
)

const Schema = `
CREATE TABLE IF NOT EXISTS memories (
    id            INTEGER PRIMARY KEY,
    text          TEXT NOT NULL,
    kind          TEXT NOT NULL,
    salience      REAL NOT NULL DEFAULT 0.5,
    confidence    REAL NOT NULL DEFAULT 0.7,
    project       TEXT NOT NULL DEFAULT '',
    source        TEXT,
    agent         TEXT NOT NULL DEFAULT '',
    created       INTEGER NOT NULL,
    last_used     INTEGER NOT NULL DEFAULT 0,
    uses          INTEGER NOT NULL DEFAULT 0,
    vec           BLOB,
    fingerprint   TEXT UNIQUE,
    superseded    INTEGER NOT NULL DEFAULT 0,
    superseded_by INTEGER NOT NULL DEFAULT 0,
    quarantined   INTEGER NOT NULL DEFAULT 0,
    pin           INTEGER NOT NULL DEFAULT 0,
    -- unflushed marks a row the cache holds and the vault does not, because the
    -- export that should have written it failed — a read-only mount, a full
    -- disk, a permissions change. Without it the split is known for exactly one
    -- call and then forgotten: the caller is told honestly that the write did
    -- not reach the vault, that caller exits, and every later reader sees a row
    -- indistinguishable from a durable one. The next index pass then reads the
    -- file, does not find the line, and forgets the memory as one the user
    -- deleted by hand — which makes "delete the index, lose nothing" false in
    -- the one command that promises it. See Unflushed and Import.
    unflushed     INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS memories_kind ON memories(kind);
-- uid's own index lives below its ALTER, for the reason the comment on that
-- migration gives: indexing it here would be indexing a column a store
-- created before this change does not have yet.

-- memory_log is the git history of memory: an append-only record of every
-- lifecycle event (created, reinforced, superseded, merged, forgotten). The
-- detail column snapshots the memory's text at the time, so the history stays
-- legible even after the memory itself is deleted.
CREATE TABLE IF NOT EXISTS memory_log (
    id     INTEGER PRIMARY KEY,
    ts     INTEGER NOT NULL,
    mem_id INTEGER NOT NULL,
    event  TEXT NOT NULL,
    detail TEXT,
    ref_id INTEGER NOT NULL DEFAULT 0,
    -- The project the memory belonged to, copied onto the line rather than
    -- joined to at read time. A join would be tidier and would also lose every
    -- forgotten memory, because forgetting deletes the row there is nothing
    -- left to join to — and the events a person most wants out of a project
    -- timeline are exactly the ones where something went away.
    project TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS memory_log_ts ON memory_log(ts);

-- digest_stamps is the hash of each kind's generated digest as logos last
-- wrote it, read by flushLocked's hand-edit guard. It has to survive the
-- process that wrote it: every "logos memory add" is its own process, so a
-- guard that only remembered its last write in a Go map never once saw its
-- own prior write and could never refuse anything — the hand-edit protection
-- A2 promises would have been a no-op for the normal CLI, only ever firing
-- inside one long-lived process such as the MCP server. Losing this table
-- (index.db deleted) is safe the same way losing unflushed's marks is: the
-- next write just has no stamp to compare against and goes through, which is
-- the existing "no stamp yet" case — never a lost memory, only a missed
-- detection of an edit that happened in the gap.
CREATE TABLE IF NOT EXISTS digest_stamps (
    kind TEXT PRIMARY KEY,
    sha  TEXT NOT NULL
);

-- memory_file_stamps is digest_stamps' counterpart for A2's per-memory files:
-- the hash of each uid's own file as logos last wrote it, read by
-- exportMemoryFile's hand-edit guard before it overwrites that file on a
-- Store/Correct/Consolidate mutation. Same survival story as digest_stamps —
-- losing this table just means the next write has no stamp to compare
-- against, never a lost memory.
CREATE TABLE IF NOT EXISTS memory_file_stamps (
    uid TEXT PRIMARY KEY,
    sha TEXT NOT NULL
);
`

func Init(db *sql.DB) error {
	if _, err := db.Exec(Schema); err != nil {
		return err
	}
	// Migrations for stores created before these columns existed. Each is a
	// no-op once applied; errors (column already present) are ignored.
	//
	// Every index over a column added here lives *below* its ALTER rather than
	// in Schema. CREATE TABLE IF NOT EXISTS is a no-op against a table that
	// already exists, so a Schema that indexes a later-added column indexes a
	// column an existing vault does not have yet — and that one hard error
	// aborts Init before any migration runs, which turns an additive change
	// into a store that will not open at all.
	db.Exec("ALTER TABLE memories ADD COLUMN superseded INTEGER NOT NULL DEFAULT 0")
	db.Exec("ALTER TABLE memories ADD COLUMN confidence REAL NOT NULL DEFAULT 0.7")
	db.Exec("ALTER TABLE memories ADD COLUMN project TEXT NOT NULL DEFAULT ''")
	db.Exec("CREATE INDEX IF NOT EXISTS memories_project ON memories(project)")
	db.Exec("ALTER TABLE memories ADD COLUMN superseded_by INTEGER NOT NULL DEFAULT 0")
	db.Exec("ALTER TABLE memories ADD COLUMN agent TEXT NOT NULL DEFAULT ''")
	db.Exec("ALTER TABLE memories ADD COLUMN pin INTEGER NOT NULL DEFAULT 0")
	// Stage 4: quarantine. Defaulting existing rows to 0 (not quarantined) is
	// what makes this additive — every memory anyone already has stays exactly
	// as visible and recallable as it was before this column existed.
	db.Exec("ALTER TABLE memories ADD COLUMN quarantined INTEGER NOT NULL DEFAULT 0")
	db.Exec("CREATE INDEX IF NOT EXISTS memories_quarantined ON memories(quarantined)")
	// Existing rows default to 0 — flushed — which is the honest answer: a row
	// written before this column existed was either exported successfully or
	// stranded by a failure nobody recorded, and guessing the second would put
	// every memory anyone already has on doctor's at-risk list.
	db.Exec("ALTER TABLE memories ADD COLUMN unflushed INTEGER NOT NULL DEFAULT 0")
	db.Exec("CREATE INDEX IF NOT EXISTS memories_unflushed ON memories(unflushed)")
	// The review switch. Empty and 0 are what every existing row honestly is:
	// no turn was cited, nothing was contested on record, and a person (or
	// nobody) accepted it — which leaves every one of them out of the switch.
	db.Exec("ALTER TABLE memories ADD COLUMN turn TEXT NOT NULL DEFAULT ''")
	db.Exec("ALTER TABLE memories ADD COLUMN contests INTEGER NOT NULL DEFAULT 0")
	db.Exec("ALTER TABLE memories ADD COLUMN auto_accepted INTEGER NOT NULL DEFAULT 0")
	// Empty is what every existing row honestly is: nobody recorded where it
	// was written, so nothing can say whether its files moved since.
	db.Exec("ALTER TABLE memories ADD COLUMN commit_sha TEXT NOT NULL DEFAULT ''")
	// '' is honest, not a placeholder to backfill later in this change: a row
	// written before this column existed predates the whole notion of a
	// content-derived id, exactly as an old row's "" commit_sha predates
	// knowing where it was written. Giving it one now would mean computing it
	// from whatever the row happens to hold today, which is a migration
	// (A4), not this additive step — and NOT NULL UNIQUE here would fail this
	// very ALTER the moment a vault has two such rows, since SQLite treats
	// every '' as the same value. A plain index is enough for the collision
	// check in insertMemory and upsert to use an index rather than a scan.
	db.Exec("ALTER TABLE memories ADD COLUMN uid TEXT NOT NULL DEFAULT ''")
	db.Exec("CREATE INDEX IF NOT EXISTS memories_uid ON memories(uid)")
	// '' is the same honest default uid itself uses, for the same reason: a row
	// written before this column existed predates the whole notion of a
	// portable supersedes link, and SupersededBy (the id-based reverse pointer,
	// cache-only, set the same moment) is exactly as true for it as it ever
	// was. No index — nothing recalls or ranks by this column, only a per-memory
	// file's own render and a reindex's parse ever read it.
	db.Exec("ALTER TABLE memories ADD COLUMN supersedes TEXT NOT NULL DEFAULT ''")
	db.Exec("ALTER TABLE memory_log ADD COLUMN project TEXT NOT NULL DEFAULT ''")
	db.Exec("CREATE INDEX IF NOT EXISTS memory_log_project ON memory_log(project, ts)")
	// Backfill what is still knowable. A log line written before the column
	// existed can be attributed if its memory is still there; one whose memory
	// has since been forgotten cannot, and stays blank rather than being
	// guessed at. That is the honest half-answer: an old timeline is partial,
	// and TimelineInProject says so rather than silently presenting it as whole.
	db.Exec(`UPDATE memory_log SET project = (
	             SELECT m.project FROM memories m WHERE m.id = memory_log.mem_id)
	         WHERE project = ''
	           AND EXISTS (SELECT 1 FROM memories m WHERE m.id = memory_log.mem_id)`)
	return nil
}

func fingerprint(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(text), " "))
}

// Fingerprint is the key Store deduplicates on, for a caller that has to say
// beforehand what a Store will skip: a preview that counted by exact text
// promised writes the Store then folded into an existing row.
func Fingerprint(text string) string { return fingerprint(text) }

// noRemoteMarker stands in for "no git repository" or "a repository with no
// origin remote" in a uid's hash input. An explicit marker, not "" folded
// into the project name: the project is a label a person renames at will,
// and hashing it would mean renaming a project changes the uid of every
// memory in it, which breaks "hashed once, never recomputed" the moment
// anyone touches the project field for an unrelated reason.
const noRemoteMarker = "no-remote"

// uidLen is how many hex characters of the sha256 digest computeUID keeps —
// 16, i.e. 64 bits. Full collision resistance is not the goal (a vault holds
// thousands of memories, not billions); it only has to make an accidental
// collision between two *different* facts negligible next to the chance of
// disk corruption, while keeping the id short enough to read in a vault
// comment. checkUIDCollision refuses rather than silently merging if the
// astronomically unlikely case still happens.
const uidLen = 16

// computeUID derives a memory's stable id from what it means rather than how
// or where it is stored: the same kind, the same wording once normalized,
// and the same originating repository, always hash to the same uid — on any
// machine, any number of times. remote is already normalized (see
// gitstate.NormalizeRemote); "" means Memory.Remote was never resolved
// (no Dir, no repository, or no origin) and is hashed as noRemoteMarker
// rather than silently treated as a real, empty identity.
//
// Called once, at creation — see Memory.Uid — and never again: a hand edit
// to text would otherwise change the uid of a memory that, as far as the
// person editing the file is concerned, is still the same fact.
func computeUID(kind Kind, text, remote string) string {
	if remote == "" {
		remote = noRemoteMarker
	}
	sum := sha256.Sum256([]byte(string(kind) + "\x00" + fingerprint(text) + "\x00" + remote))
	return hex.EncodeToString(sum[:])[:uidLen]
}

// checkUIDCollision refuses a write whose uid already belongs to a memory
// with different text. The two are only ever the same canonical form if
// their fingerprints (and so their text) match, and that case is caught
// earlier, by the fingerprint UNIQUE column, before this is reached — so a
// mismatch here can only mean two different facts hashed to the same
// truncated digest, the rare case uidLen is sized against. Per invariant 3,
// that gets reported, never a silent overwrite of one memory's id with
// another's.
func checkUIDCollision(db *sql.DB, uid, text string) error {
	if uid == "" {
		return nil
	}
	var existing string
	if err := db.QueryRow("SELECT text FROM memories WHERE uid = ? AND text != ?", uid, text).Scan(&existing); err == nil {
		return fmt.Errorf("uid %s collides between %q and %q — two different memories hashed to the same id, which should be astronomically rare; this needs a human look, not a silent overwrite",
			uid, oneLine(existing), oneLine(text))
	}
	return nil
}

// A Receipt says what actually happened to a memory that was stored.
//
// "Saved" is not one outcome. The same call can create a memory, corroborate
// one that already existed, land in quarantine awaiting review, or do nothing
// — and a caller that cannot tell those apart will report all four as success.
// That matters most across MCP, where an agent tells the user it remembered
// something: it should be able to say whether it learned a new fact, confirmed
// an old one, or just queued something for the user to look at.
type Receipt struct {
	Outcome string `json:"outcome"` // EvCreated, EvReinforced, EvQuarantined, or OutcomeNoop
	ID      int64  `json:"id"`
	// Ref is the memory that was reinforced, when the store folded into an
	// existing one instead of adding a twin.
	Ref int64 `json:"ref,omitempty"`
	// StillQueued is set when the memory reinforced is itself waiting in
	// quarantine. Dedup matches queued rows too, and "already knew that" about
	// a fact recall will not return is a receipt contradicted one call later.
	StillQueued bool `json:"still_queued,omitempty"`
	// Contested names the memory this one contradicts, when that is why it
	// queued. "Queued for review" with no reason is the receipt that trains a
	// user to stop reading receipts; the one fact that makes the queue worth
	// opening is which existing memory is now in dispute.
	Contested     int64  `json:"contested,omitempty"`
	ContestedText string `json:"contested_text,omitempty"`
	// Redactions is what Store masked out of the text before keeping it.
	Redactions []secret.Redaction `json:"redactions,omitempty"`
	// QueueRestored and QueueRejected are what a queued store adopted from a
	// hand edit to the review queue file before inserting: lines the user added,
	// and lines they deleted, which rejects those proposals. The store does it
	// on the way to rewriting the file, and a caller that cannot see it reports
	// "queued" on a call that also discarded something in the user's name.
	QueueRestored int `json:"queue_restored,omitempty"`
	QueueRejected int `json:"queue_rejected,omitempty"`
}

// OutcomeNoop means nothing was stored — there was nothing to store.
const OutcomeNoop = "noop"

// Created reports whether the store added a new, immediately-active memory,
// which is what most callers actually want to branch on. A quarantined
// arrival is deliberately excluded — it exists in the store, but nothing may
// treat it as learned until a human accepts it.
func (r Receipt) Created() bool { return r.Outcome == EvCreated }

// Queued reports whether the store landed in quarantine rather than going
// active — the signal a caller uses to tell the user "queued for review"
// instead of "remembered".
func (r Receipt) Queued() bool { return r.Outcome == EvQuarantined }

// ErrOnlySecret is Store refusing a memory that was nothing but a credential,
// or a span the person marked <private>.
// Its own value so a bulk caller can count these as refusals rather than
// stopping on the first one, or reporting them as failures to write.
var ErrOnlySecret = errors.New("nothing to remember once the credential or <private> span in it was kept out — neither is stored as a memory")

// Store embeds a memory and saves it, deduplicated on its normalised text so
// the same fact learned twice does not accumulate. The receipt distinguishes a
// new memory from a corroborated one.
func Store(db *sql.DB, p *provider.Provider, embedModel string, m *Memory) (Receipt, error) {
	if strings.TrimSpace(m.Text) == "" {
		return Receipt{Outcome: OutcomeNoop}, nil
	}
	// Before the dedup fingerprint and the embedding see the text, so the
	// credential is not in the index, the file, or a vector derived from it
	// (#209). Every source is masked, not just mcp: `logos remember` is typed
	// by a person who pasted the same key.
	var redactions []secret.Redaction
	m.Text, redactions = secret.Mask("memory", m.Text)
	// Asked after masking too: a memory that was only a pasted key, or only a
	// <private> span, cleared the check above and was stored as the fact
	// "[REDACTED]" or "[private]". Refused, not a noop, so the agent learns
	// why nothing was kept.
	if secret.NothingLeft(m.Text) {
		return Receipt{Outcome: OutcomeNoop, Redactions: redactions}, ErrOnlySecret
	}
	if m.Created == 0 {
		m.Created = time.Now().Unix()
	}
	if m.Salience == 0 {
		m.Salience = 0.5
	}
	if m.Confidence == 0 {
		m.Confidence = defaultConfidence(m.Source)
	}
	// After masking, so the uid is of the text actually kept, not the raw
	// input with a credential still in it — the same reason fingerprint is
	// computed post-mask. Guarded on m.Uid == "" because this is the one
	// place a uid is ever assigned: see Memory.Uid and computeUID.
	if m.Uid == "" {
		m.Uid = computeUID(m.Kind, m.Text, m.Remote)
	}

	// Everything from here to the flush happens under one lock, held against
	// every other process on this machine. The reconcile, the insert and the
	// export are not three operations that each need protecting — they are one
	// operation with a hole in the middle, and the hole is where the row exists
	// in the index but not in the file. A reconcile from another agent's MCP
	// server landing in it reads the row's absence as a line the user deleted
	// and forgets it. See withKind.
	var receipt Receipt
	err := withKind(db, m.Kind, func() error {
		var err error
		receipt, err = storeLocked(db, p, embedModel, m)
		return err
	})
	receipt.Redactions = redactions
	return receipt, err
}

// storeLocked is the body of Store, run with the kind's lock held.
func storeLocked(db *sql.DB, p *provider.Provider, embedModel string, m *Memory) (Receipt, error) {
	var vec []byte
	var qvec []float32
	if p != nil {
		vecs, err := p.Embed(embedModel, []string{m.Text})
		if err == nil && len(vecs) == 1 {
			qvec = vecs[0]
			vec = floatsToBlob(qvec)
		}
	}

	// Semantic dedup: the model paraphrases the same fact differently every time
	// it re-extracts it, so exact-text dedup lets re-learning bloat the store.
	// If an existing memory is near-identical in meaning, reinforce it instead of
	// adding a twin — this is what keeps the store from growing on repetition.
	// A re-statement is corroboration, so it also lifts confidence.
	if qvec != nil {
		if id, ok := nearestMemory(db, qvec, m.Text, DedupThreshold); ok {
			db.Exec("UPDATE memories SET salience = MIN(1.0, salience + 0.05), confidence = MIN(1.0, confidence + 0.05), uses = uses + 1 WHERE id = ?", id)
			logEvent(db, id, EvReinforced, m.Text, 0)
			err := errors.Join(exportMemoryFile(db, m.Kind, id), flushLocked(db, m.Kind))
			return Receipt{Outcome: EvReinforced, ID: id, Ref: id, StillQueued: isQueued(db, id)}, err
		}
	}

	// Review only what is actually in dispute.
	//
	// Quarantining every agent write was the safe default and the wrong one:
	// the MCP path is the only path an agent has, so "review everything" meant
	// nothing the agent learned reached the next agent until a person sat down
	// and typed `logos review`. Nobody does that, and a memory system whose
	// contents are all waiting in a queue has no memory — it has lost the facts
	// just as thoroughly as one that never stored them, only more quietly.
	//
	// A contradiction is the one case a human is genuinely needed for. The
	// agent can say "staging runs on 9090"; it cannot know whether that
	// replaces "staging runs on 8080" or one of the two is simply wrong. Every
	// other write — a new fact, a restatement, a fact about a different thing —
	// is something the agent was told and has no reason to doubt.
	//
	// Detected with or without an embedding runtime — see contestedMemory for
	// the lexical arm and why it is not optional.
	var contested int64
	var contestedText string
	if m.ReviewIfContested && !m.Quarantined {
		if id, text, ok := contestedMemory(db, qvec, m.Text); ok {
			m.Quarantined = true
			m.Contests = id
			contested, contestedText = id, text
		}
	}

	if m.Quarantined {
		// A proposal is written down too. Not into memories/<kind>.md — that
		// would defeat quarantine — but into the queue file, so a review the
		// user has not got to yet survives deleting the cache. See
		// internal/memory/pendingstore.go. That file is rewritten whole, so it
		// gets what the kind file got above: hand edits adopted before the
		// insert, and the queue lock held from there through the write.
		var rec Receipt
		err := withPending(db, func(dir string) error {
			restored, rejected, err := reconcilePendingLocked(db, dir)
			if err != nil {
				return err
			}
			rec, err = insertLocked(db, m, vec)
			rec.QueueRestored, rec.QueueRejected = restored, rejected
			if err != nil || rec.Outcome != EvQuarantined {
				return err
			}
			rec.Contested, rec.ContestedText = contested, contestedText
			return flushPendingLocked(db, dir)
		})
		return rec, err
	}
	rec, err := insertLocked(db, m, vec)
	if err != nil {
		return rec, err
	}
	// EvQuarantined never reaches here as a memory file — a proposal is filed
	// in the queue (see storeLocked's own comment above), and giving it one
	// here would defeat quarantine the same way writing it to memories/<kind>.md
	// would. EvCreated and EvReinforced (the exact-text duplicate hit in
	// insertLocked, which bumps uses in the row but never wrote that through
	// before this fix) both change a row this kind's vault already has — and
	// filing it the same way keeps that bump from being an SQLite-only fact a
	// `logos index` run would silently roll back.
	if rec.Outcome != EvCreated && rec.Outcome != EvReinforced {
		return rec, err
	}
	return rec, errors.Join(exportMemoryFile(db, m.Kind, rec.ID), flushLocked(db, m.Kind))
}

// insertLocked is the row half of storeLocked: the insert, and the event that
// says what it was. The caller holds whichever lock covers the file the row
// belongs in, and writes that file.
func insertLocked(db *sql.DB, m *Memory, vec []byte) (Receipt, error) {
	dup, err := insertMemory(db, m, vec)
	if err != nil {
		return Receipt{}, err
	}

	// The fingerprint already existed — the same sentence, word for word. That
	// is corroboration too, and reporting it as a silent no-op is how a caller
	// ends up telling the user it saved something that was already there.
	if dup > 0 {
		db.Exec("UPDATE memories SET uses = uses + 1 WHERE id = ?", dup)
		logEvent(db, dup, EvReinforced, m.Text, 0)
		m.ID = dup
		return Receipt{Outcome: EvReinforced, ID: dup, Ref: dup, StillQueued: isQueued(db, dup)}, nil
	}

	if m.Quarantined {
		// Quarantined arrivals get their own event, not EvCreated — the
		// timeline should be able to say "proposed" and "accepted" as two
		// distinct moments, the same way it already distinguishes created
		// from reinforced. See Accept in quarantine.go for the other half.
		logEvent(db, m.ID, EvQuarantined, m.Text, 0)
		return Receipt{Outcome: EvQuarantined, ID: m.ID}, nil
	}
	logEvent(db, m.ID, EvCreated, m.Text, 0)
	return Receipt{Outcome: EvCreated, ID: m.ID}, nil
}

// idAttempts bounds the retry below. Eight writers colliding on one number is
// already an unusual amount of concurrency for a personal vault; sixteen rounds
// of losing that race is a symptom, not a case to keep quietly retrying.
const idAttempts = 16

// insertMemory allocates an id and writes the row. It returns the id of an
// existing memory when the same sentence is already stored, and sets m.ID when
// it created one.
//
// This exists because "allocate then insert" was two statements with nothing
// between them, and nextID is a MAX(id) read. Two agents calling `remember` at
// the same moment — which is the ordinary case for this product, since Claude
// Code and Cursor each run their own MCP server against one vault — both read
// the same maximum and both tried to insert the same number. INSERT OR IGNORE
// swallowed the primary key conflict, RowsAffected came back 0, the fingerprint
// lookup below found nothing because the two memories said different things,
// and Store returned Receipt{Outcome: OutcomeNoop} with a nil error: the memory
// was dropped and the agent was told the call succeeded. Eight concurrent
// remembers left two memories.
//
// The fix is to notice losing the race and take another number. A conflict on
// the id is retryable — someone else got there first, the next MAX is higher.
// A conflict on the fingerprint is not: it means this exact text is already
// stored, which is the corroboration path the caller wants told apart from a
// fresh write. Those two are distinguished by asking who owns the fingerprint,
// because INSERT OR IGNORE cannot say which constraint it ignored.
//
// Exhausting the attempts is an error rather than a silent no-op. A memory the
// system could not store is a thing the user must hear about; the whole failure
// this replaces was that it looked like success.
func insertMemory(db *sql.DB, m *Memory, vec []byte) (int64, error) {
	fp := fingerprint(m.Text)
	// Checked before the insert, not relied on as a constraint: see the comment
	// on checkUIDCollision for why uid has no UNIQUE index.
	if err := checkUIDCollision(db, m.Uid, m.Text); err != nil {
		return 0, err
	}
	for range idAttempts {
		// The id is chosen rather than left to the rowid counter, so a forgotten
		// memory's number is never handed to an unrelated one. See nextID.
		id := nextID(db)
		res, err := db.Exec(
			`INSERT OR IGNORE INTO memories (id, text, kind, salience, confidence, project, source, agent, created, vec, fingerprint, quarantined, turn, contests, commit_sha, uid, supersedes)
			 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, m.Text, string(m.Kind), m.Salience, m.Confidence, m.Project, m.Source,
			m.Agent, m.Created, vec, fp, boolToInt(m.Quarantined), m.Turn, m.Contests, m.Commit, m.Uid, m.Supersedes)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			m.ID = id
			return 0, nil
		}
		var owner, replaced int64
		if db.QueryRow("SELECT id, superseded FROM memories WHERE fingerprint = ?", fp).Scan(&owner, &replaced) == nil && owner > 0 {
			if !m.Reinstate || replaced == 0 {
				return owner, nil
			}
			// Reinforcing a replaced row reports a success recall never shows.
			// Freed as Correct frees it; a rebuild would too, since the row is
			// out of the vault already.
			if _, err := db.Exec("UPDATE memories SET fingerprint = NULL WHERE id = ?", owner); err != nil {
				return 0, err
			}
			continue
		}
		// Nobody owns the fingerprint, so what was rejected was the id: another
		// writer took it between the MAX read and the insert. Go round again.
	}
	return 0, fmt.Errorf("could not store %q: %d id collisions in a row, which means something else is writing to this vault at the same time",
		oneLine(m.Text), idAttempts)
}

// SourceCheckpoints marks a memory promoted from a decision that held across
// checkpoints (see ops.PromoteDecisions). Resume lists it with the decisions,
// not the memories, because that is where its sources were.
const SourceCheckpoints = "checkpoints"

// defaultConfidence seeds a memory's confidence from how it was learned. A fact
// the user typed or a tool asserted is near-certain; one inferred from the drift
// of a conversation is a hypothesis that corroboration must earn up.
func defaultConfidence(source string) float64 {
	switch source {
	case "manual":
		return 0.9
	case "mcp":
		return 0.85
	case "conversation", "":
		return 0.6
	case "dream":
		// Synthesised offline by the nightly consolidation pass — a hypothesis,
		// not something the user said. It must earn belief through corroboration
		// and never outranks a stated fact at equal relevance.
		return 0.5
	default:
		return 0.7
	}
}

// DedupThreshold is how close a new memory must be to an existing one to be
// treated as the same fact. High, so genuinely distinct facts about the same
// subject are kept; only near-restatements collapse.
//
// The threshold alone was not enough — records that share a sentence frame and
// differ only in a number sit above it. It is now one of two conditions, the
// other being sameFact.
const DedupThreshold = 0.87

// nearestMemory returns the id of the most-similar active memory if it clears
// the threshold — the write-time guard against near-duplicate accumulation.
//
// text is the statement being stored, and it is not optional: a candidate that
// asserts a different value is rejected however close its vector is. See
// sameFact for why. Candidates are considered in similarity order, so a genuine
// restatement sitting just behind a value-differing twin is still found.
//
// Deliberately not filtered on quarantined: a fresh arrival that restates an
// already-accepted memory should corroborate it, same as always, and an
// arrival that restates something still sitting in the queue should reinforce
// that pending entry rather than queuing a second copy of the same proposal.
// Either way the review queue stays one line per fact instead of growing every
// time an agent repeats itself.
func nearestMemory(db *sql.DB, query []float32, text string, threshold float64) (int64, bool) {
	rows, err := db.Query(`SELECT id, text, vec FROM memories WHERE superseded = 0 AND vec IS NOT NULL`)
	if err != nil {
		return 0, false
	}
	defer rows.Close()
	var bestID int64
	best := threshold
	for rows.Next() {
		var id int64
		var candidate string
		var vec []byte
		if rows.Scan(&id, &candidate, &vec) != nil || len(vec) == 0 {
			continue
		}
		sim := cosine(query, blobToFloats(vec))
		if sim < best || !sameFact(text, candidate) {
			continue
		}
		best = sim
		bestID = id
	}
	return bestID, bestID != 0
}

// contestedMemory returns the stored memory this text contradicts — same claim,
// different value — if there is one.
//
// It is nearestMemory's mirror image, and deliberately built from the same two
// conditions. nearestMemory wants a neighbour that clears the threshold *and*
// says the same thing, so it can fold the two together. This wants a neighbour
// that clears the same threshold and asserts a *different value*, because that
// is the pair a machine must not silently pick between: "staging runs on 8080"
// and "staging runs on 9090" are one question, not two facts, and only the
// person knows which is current.
//
// DifferingFactValues, not !sameFact: sameFact is also false for two parallel
// facts about different subjects (see DifferentSubjects), and those are not in
// dispute at all — they are exactly the ordinary new fact this rule exists to
// let through. Using !sameFact here would queue half the writes and put us back
// where we started.
//
// Quarantined rows are candidates too, matching nearestMemory. A proposal that
// contradicts a proposal is still an open question, and answering it against
// only half the record would let the second one through unremarked.
//
// There is a lexical arm because there has to be one. Half this project's pitch
// is that it needs no model at all, and an install with no embedding runtime has
// no vectors to compare — so a vector-only rule would mean the guard silently
// never fires for exactly the users the "0 MB of model required" line brings in,
// and every contradiction would auto-accept. The fallback is the same shape as
// internal/contextpack's disagree: about the same thing, asserting different
// values. It differs in one deliberate way — DifferingFactValues rather than
// DifferingValues, so zero counts as a value. "retries at 0" against "retries
// at 3" is a decision reversed, and the reviewer is the only one who knows
// which way it went.
func contestedMemory(db *sql.DB, query []float32, text string) (int64, string, bool) {
	rows, err := db.Query(`SELECT id, text, vec FROM memories WHERE superseded = 0`)
	if err != nil {
		return 0, "", false
	}
	defer rows.Close()
	subject := textmatch.Subject(text)
	var bestID int64
	var bestText string
	best := DedupThreshold
	// A reversal is decided by its text, not held to DedupThreshold: the two
	// sentences are one frame with a word swapped or denied, which is stronger
	// evidence of one claim than any vector, and nomic puts "…is postgres" and
	// "…is mysql" at 0.801, below the threshold. The vector only ranks.
	var revID int64
	var revText string
	revSim := -2.0
	for rows.Next() {
		var id int64
		var candidate string
		var vec []byte
		if rows.Scan(&id, &candidate, &vec) != nil {
			continue
		}
		// Another model's vector is no vector: cosine scores the length
		// mismatch 0, below DedupThreshold, which would skip the row before the
		// lexical arm could see it (#256).
		hasVec := len(query) > 0 && len(vec) == 4*len(query)
		if textmatch.Reverses(text, candidate) {
			sim := -1.0
			if hasVec {
				sim = cosine(query, blobToFloats(vec))
			}
			if sim > revSim {
				revSim, revID, revText = sim, id, candidate
			}
			continue
		}
		// A contradiction asserts a different value for the same claim. Check
		// that first: it is the cheap half, and no amount of similarity makes
		// two statements that agree on their values a dispute.
		if !textmatch.DifferingFactValues(text, candidate) {
			continue
		}
		if hasVec {
			if sim := cosine(query, blobToFloats(vec)); sim >= best {
				best, bestID, bestText = sim, id, candidate
			}
			continue
		}
		// No vector on one side or the other. First lexical match wins rather
		// than ranking: without a vector there is no score to rank by, and the
		// answer this produces — one memory the user is asked to settle — does
		// not get better by picking a different one of several disputes.
		if bestID == 0 && textmatch.Overlap(subject, textmatch.Subject(candidate)) >= textmatch.Related {
			bestID, bestText = id, candidate
		}
	}
	if revID != 0 {
		return revID, revText, true
	}
	return bestID, bestText, bestID != 0
}

// sameFact is the second opinion the embedding cannot give.
//
// Cosine similarity is a judgement about topic, and two records in the same
// sentence frame are the same topic by construction. Measured against
// nomic-embed-text: "the server in rack 12 is running hot" and "…rack 13…"
// score 0.958; "$38" against "$42" scores 0.978. Both are well past any dedup
// threshold, and both are two facts rather than one said twice. The digits are
// the whole content of the difference and are close to invisible to the model.
//
// So a merge additionally requires that the two statements do not assert
// different values. The asymmetry is the point: a duplicate that survives costs
// a line in a file the user can delete, and a fact merged away is gone for good
// — the text is never written, so neither the vault copy nor the log can bring
// it back.
//
// That reasoning was applied to numbers and stopped there, which left the same
// hole open for every other kind of distinguishing word. Twenty facts of the
// form "kestrel handles <area> through a dedicated service" collapse to five,
// and each destroyed one reports "already knew that — reinforced memory #1"
// about a memory concerning a different area entirely. A silent loss is bad; a
// silent loss with a confident receipt denying it is worse, because it is the
// receipt that stops the user checking.
//
// So the second condition is now the general one: when each statement names
// something the other does not, they are two facts whatever their vectors say.
// A restatement that merely adds or drops words still collapses, because one
// side's subject is contained in the other's — see DifferentSubjects.
//
// And a statement that takes the other back is never the same fact, however
// few words it adds: "we no longer deploy staging with kubernetes" was folded
// into the fact it reverses, which gained confidence from its own reversal.
func sameFact(incoming, existing string) bool {
	if textmatch.DifferingFactValues(incoming, existing) || textmatch.Reverses(incoming, existing) {
		return false
	}
	return !textmatch.DifferentSubjects(incoming, existing)
}

// Recall returns the memories most relevant to a query, by embedding similarity.
// The used memories have their reinforcement bumped, so what proves useful
// stays fresh — memory that is exercised persists, memory that never helps fades
// in the ranking.
func Recall(db *sql.DB, p *provider.Provider, embedModel, query string, k int) ([]Memory, error) {
	// With no embedding — no runtime, no model pulled, or LOGOS_EMBED=off — rank
	// by keyword and still honour k. The fallback used to be every memory,
	// salience-first: `recall "who owns billing" limit 3` on forty memories
	// returned forty, and billing came first only if it happened to be salient.
	var qvec []float32
	if p != nil {
		if vecs, err := p.Embed(embedModel, []string{query}); err == nil && len(vecs) > 0 {
			qvec = vecs[0]
		}
	}
	mems, err := recallByVec(db, qvec, k, query)
	if err != nil {
		return nil, err
	}
	touchRecalled(db, mems, time.Now().Unix())
	return mems, nil
}

// touchRecalled counts each memory a recall returned as used, and carries the
// new recall time into that memory's own file once a day.
//
// It used to update the row and nothing else. used= and uses= are in the vault
// line so a rebuild keeps them, but the line was rewritten only when the memory
// changed for some other reason — so deleting the index and running `logos
// index` restarted the clock of every memory recalled since, and a fact used
// yesterday came back as one nobody had needed since it was written. Decay
// ranks by that clock and `logos show` offers what it says has faded for
// forgetting.
//
// The vault is written before the row, so a crash between them leaves a row
// behind the file, which the next recall or index fixes. Once a day, measured
// from the used= the file holds and not from the row: the row moves on every
// recall, so a throttle read from it never let a memory recalled daily reach
// its file again. A rebuild can still lose the uses since the file was last
// written — at most a day's — which a clock read in weeks does not feel.
//
// A file write that fails is reported on stderr, not returned: the recall's
// answer is still right, and failing the read over its bookkeeping would cost
// the agent the memories it asked for.
func touchRecalled(db *sql.DB, mems []Memory, now int64) {
	byKind := map[Kind][]Memory{}
	for _, m := range mems {
		byKind[m.Kind] = append(byKind[m.Kind], m)
	}
	for kind, ms := range byKind {
		if err := carryRecallTimes(db, kind, ms, now); err != nil {
			// stderr, never stdout: stdout is the MCP JSON-RPC transport.
			fmt.Fprintf(os.Stderr, "logos: a recall time did not reach the vault, so a rebuild of the index will lose it: %v\n", err)
		}
		for _, m := range ms {
			_, _ = db.Exec("UPDATE memories SET last_used = ?, uses = uses + 1 WHERE id = ?", now, m.ID)
		}
	}
}

// carryRecallTimes rewrites uses= and used= in the files of the memories
// whose file is a day or more behind, and nothing else in them.
//
// Not exportMemoryFile: that renders the whole line from the row, and a
// recall is a read — right after a rebuild there is no file stamp, so the
// hand-edit guard has nothing to compare and a correction typed into the file
// since would be written over with the row's old text. Patching the two
// fields leaves any edit standing, and the stamp is moved on only when the
// file was the one logos last wrote, so an edit the guard should catch is
// never laundered into one it accepts.
//
// One lock per kind, taken without waiting. A busy lock skips the write; the
// file is unchanged, so the next recall finds it still due and tries again.
func carryRecallTimes(db *sql.DB, kind Kind, ms []Memory, now int64) error {
	dir := vaultFor(db)
	if dir == "" {
		return nil
	}
	var due []Memory
	for _, m := range ms {
		if m.Uid == "" {
			continue
		}
		raw, err := os.ReadFile(memoryFilePath(dir, kind, m.Uid))
		if err != nil {
			// No file yet — a row the migration has not reached — is not this
			// path's to create.
			continue
		}
		if used, ok := fileUsage(string(raw)); ok && now-used < 86400 {
			continue
		}
		due = append(due, m)
	}
	if len(due) == 0 {
		return nil
	}
	g, held, err := vault.TryLock(dir, "memory-"+string(kind))
	if err != nil || !held {
		return err
	}
	defer g.Unlock()
	var errs []error
	for _, m := range due {
		path := memoryFilePath(dir, kind, m.Uid)
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		patched, ok := patchUsage(string(raw), m.Uses+1, now)
		if !ok {
			errs = append(errs, fmt.Errorf("memories/%s/%s.md has no uses= to update", kind, m.Uid))
			continue
		}
		last, stamped := fileStampSeen(db, m.Uid)
		pending, pendingStamped := fileStampSeen(db, pendingUID(m.Uid))
		mine, _ := ours(sha256.Sum256(raw), last, stamped, pending, pendingStamped)
		if mine {
			fileStamp(db, pendingUID(m.Uid), sha256.Sum256([]byte(patched)))
		}
		if err := vault.WriteAtomic(path, []byte(patched)); err != nil {
			errs = append(errs, fmt.Errorf("memory #%d: %w", m.ID, err))
			continue
		}
		if mine {
			settleFileStamp(db, m.Uid, sha256.Sum256([]byte(patched)))
		}
	}
	return errors.Join(errs...)
}

// fileUsage is the used= time on a memory file's bookkeeping comment, and
// whether it had one — a never-recalled memory's line carries none.
func fileUsage(raw string) (int64, bool) {
	var m Memory
	for _, line := range strings.Split(raw, "\n") {
		if i := strings.Index(line, "<!--"); strings.HasPrefix(line, "- ") && i >= 0 {
			applyMeta(&m, line[i:])
			return m.LastUsed, m.LastUsed > 0
		}
	}
	return 0, false
}

// patchUsage sets uses= and used= in the comment of a memory file's bullet,
// adding used= after uses= where renderLine would put it. Only the comment is
// touched: the memory's text sits before it and may itself contain "uses=".
func patchUsage(raw string, uses int, now int64) (string, bool) {
	lines := strings.Split(raw, "\n")
	for li, line := range lines {
		from := strings.Index(line, "<!--")
		to := strings.LastIndex(line, "-->")
		if !strings.HasPrefix(line, "- ") || from < 0 || to < from {
			continue
		}
		used := "used=" + time.Unix(now, 0).UTC().Format(time.RFC3339)
		var out []string
		found := false
		for _, f := range strings.Fields(line[from+len("<!--") : to]) {
			switch {
			case strings.HasPrefix(f, "uses="):
				out = append(out, fmt.Sprintf("uses=%d", uses), used)
				found = true
			case strings.HasPrefix(f, "used="):
			default:
				out = append(out, f)
			}
		}
		if !found {
			return raw, false
		}
		lines[li] = line[:from] + "<!-- " + strings.Join(out, " ") + " " + line[to:]
		return strings.Join(lines, "\n"), true
	}
	return raw, false
}

// recallByVec ranks stored memories using hybrid retrieval (vector + BM25 fused)
// blended with effective salience. queryText drives the lexical arm; pass "" to
// fall back to pure vector. On LongMemEval-S the words lift recall@5 from 90.6%
// to 97.9% over the vector alone, which is why live recall runs both.
func recallByVec(db *sql.DB, query []float32, k int, queryText string) ([]Memory, error) {
	return recallScoped(db, query, k, queryText, "", Procedure, false)
}

// recallScoped is recallByVec with an optional project filter. An empty project
// recalls everything (global view); a named project narrows to that work's own
// memory plus global memories, which is what project-scoped recall wants.
//
// kind and onlyKind together decide how procedures are handled: every ordinary
// recall path passes (Procedure, false) to exclude them, and RecallProcedures
// passes (Procedure, true) to see nothing else. A procedure is instruction-
// shaped how-to, not a fact about the user, and competes for the same 14%
// context-pack share the memories section already has too little of — so it
// must never reach ordinary recall by default, and this is the one place that
// guarantee is enforced at the SQL level rather than left to callers to
// remember.
func recallScoped(db *sql.DB, query []float32, k int, queryText, project string, kind Kind, onlyKind bool) ([]Memory, error) {
	// A model picks its own tool arguments, and -1 for "no limit" is a common
	// guess; it reached `mems[:k]` below and panicked, taking the whole MCP
	// server with it. 0 was quieter and worse — an empty result reads as "this
	// project knows nothing". Clamped here because every recall path funnels
	// through this function, so no caller can reintroduce it.
	if k < 1 {
		k = 1
	}
	// quarantined = 0 is the enforcement point for "a quarantined memory must
	// not be returned by normal recall" — every read path funnels through here
	// or through All/AllInProject below, so this one line is what makes the
	// guarantee real rather than aspirational.
	//
	// PinNever is excluded in the same clause and for the same reason, rather
	// than after ranking: it is what "never include" is for, and a memory that
	// never reaches the candidate list cannot leak in via a generous k or a
	// scoring quirk.
	q := `SELECT id, text, kind, salience, confidence, project, source, agent, created, last_used, uses, vec, pin, commit_sha, uid FROM memories WHERE superseded = 0 AND quarantined = 0 AND pin != ?`
	args := []any{PinNever}
	if project != "" {
		q += " AND (project = ? OR project = '')"
		args = append(args, project)
	}
	if kind != "" {
		if onlyKind {
			q += " AND kind = ?"
		} else {
			q += " AND kind != ?"
		}
		args = append(args, string(kind))
	}
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var mems []Memory
	var cands []Candidate
	for rows.Next() {
		var m Memory
		var kind string
		var vec []byte
		if err := rows.Scan(&m.ID, &m.Text, &kind, &m.Salience, &m.Confidence, &m.Project, &m.Source, &m.Agent, &m.Created, &m.LastUsed, &m.Uses, &vec, &m.Pin, &m.Commit, &m.Uid); err != nil {
			return nil, err
		}
		m.Kind = Kind(kind)
		// A row with no vector stays a candidate. It is what a memory stored
		// while no runtime answered looks like, and skipping it dropped that
		// memory from recall and resume for good once a runtime came up — the
		// lexical arm below can still find it; Fuse leaves it out of the vector arm.
		mems = append(mems, m)
		cands = append(cands, Candidate{ID: fmt.Sprint(m.ID), Text: m.Text, Vec: blobToFloats(vec)})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	fused := Fuse(queryText, query, cands) // normalised 0..1 relevance per candidate
	// Filtered before scoring, not after: every caller reinforces what this
	// returns, so a memory that leaks through here is also made likelier to
	// leak through the next time (#44).
	evidence := Evidence(queryText, query, cands)
	var kept []Memory
	var keptRel []float64
	for i := range mems {
		// A pin is the user saying "always", which is why it outranks the floor.
		if (i < len(evidence) && evidence[i]) || mems[i].Pin == PinAlways {
			kept = append(kept, mems[i])
			keptRel = append(keptRel, fused[i])
		}
	}
	mems, fused = kept, keptRel
	now := time.Now().Unix()
	for i := range mems {
		rel := 0.0
		if i < len(fused) {
			rel = fused[i]
		}
		// Relevance dominates; effective salience (decay + reinforcement) breaks
		// ties toward what currently matters, scaled by how much we trust the
		// memory so a shaky fact does not outrank a certain one at equal relevance.
		//
		// Swept 0.50-1.00 (in steps of 0.05, plus 0.75) against
		// `logos bench continuity --logos-only`: every value produced the same
		// 84.4% pass, 89.1% recall, 16.7% leak. Not because the corpus is
		// smaller than maxRelated=10 — the memory scenarios seed ~31 candidates
		// (internal/eval/scenarios.go's noiseFacts(30) plus one target fact),
		// well past that cutoff. It's that the noise is topically inert
		// (office-trivia filler: wifi passwords, invoice deadlines) against
		// queries about a specific fact, so relevance alone separates the
		// target by a wide enough margin that no split of the remaining 15%
		// between salience and confidence can push a noise candidate above it
		// or the target below the cut. Left at 0.85/0.15 because the sweep
		// gave no evidence to move it — re-running this sweep expecting a
		// different verdict needs scenarios where distractors are close in
		// relevance to the target, not just numerous.
		//
		// The sweep predates the current rrfK, where one place near the top of
		// an arm is worth about as much as this whole share. So salience decides
		// between memories that match equally well, which Fuse scores level, and
		// seldom overturns a better match.
		mems[i].Score = rel*0.85 + EffectiveSalience(mems[i], now)*mems[i].Confidence*0.15
	}
	sortByScore(mems)
	// A pinned memory belongs in the pack regardless of where it lands here —
	// pack assembly asks for it separately (see contextpack's use of Pinned)
	// rather than depending on it surviving this cutoff, so no special case is
	// needed in this function for PinAlways.
	if len(mems) > k {
		mems = mems[:k]
	}
	return mems, nil
}

// RecallInProject is Recall narrowed to a project's memory (plus global memory).
func RecallInProject(db *sql.DB, p *provider.Provider, embedModel, query, project string, k int) ([]Memory, error) {
	// The no-provider fallback must still honour the project, or scoping is a
	// no-op on every machine without a model runtime — which since the MCP
	// server learned to start without one is a supported configuration, not an
	// edge case. That fallback ranks by keyword alone; see Recall.
	var qvec []float32
	if p != nil {
		if vecs, err := p.Embed(embedModel, []string{query}); err == nil && len(vecs) > 0 {
			qvec = vecs[0]
		}
	}
	mems, err := recallScoped(db, qvec, k, query, project, Procedure, false)
	if err != nil {
		return nil, err
	}
	touchRecalled(db, mems, time.Now().Unix())
	return mems, nil
}

// RecallProcedures returns the vault's procedure-kind memories bearing on a
// query, unscoped by project — deliberately, mirroring deadend.Collect, which
// searches every project on purpose because the procedure that would help was
// quite possibly recorded on a different project than the one being asked
// about. internal/procedure.Check takes it from here to rank and flag
// cross-project hits; this function's only job is "every stored procedure",
// the way Collect's is "every recorded dead end".
func RecallProcedures(db *sql.DB, p *provider.Provider, embedModel, query string, k int) ([]Memory, error) {
	if p == nil {
		mems, err := All(db)
		return excludeNever(filterKind(mems, Procedure, true)), err
	}
	vecs, err := p.Embed(embedModel, []string{query})
	if err != nil || len(vecs) == 0 {
		mems, err := All(db)
		return excludeNever(filterKind(mems, Procedure, true)), err
	}
	mems, err := recallScoped(db, vecs[0], k, query, "", Procedure, true)
	if err != nil {
		return nil, err
	}
	touchRecalled(db, mems, time.Now().Unix())
	return mems, nil
}

// All returns every active memory, most salient first — the fallback and the
// CLI view. Superseded memories are excluded (they are history, not truth).
func All(db *sql.DB) ([]Memory, error) {
	rows, err := db.Query(
		`SELECT id, text, kind, salience, confidence, project, source, agent, created, last_used, uses, superseded_by, pin, commit_sha, uid FROM memories WHERE superseded = 0 AND quarantined = 0 ORDER BY salience DESC, created DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		var m Memory
		var kind string
		if err := rows.Scan(&m.ID, &m.Text, &kind, &m.Salience, &m.Confidence, &m.Project, &m.Source, &m.Agent, &m.Created, &m.LastUsed, &m.Uses, &m.SupersededBy, &m.Pin, &m.Commit, &m.Uid); err != nil {
			return nil, err
		}
		m.Kind = Kind(kind)
		out = append(out, m)
	}
	return out, rows.Err()
}

// AllEver is All with the superseded memories kept in, for a reader asking what
// was held at some past moment rather than what is held now: a memory a
// correction has since replaced was still the vault's belief the day before.
// Quarantined ones stay out — nothing was relying on them. The map holds one
// entry for each superseded memory, valued with when the log says it was
// superseded, or 0 where the log has no such line.
func AllEver(db *sql.DB) ([]Memory, map[int64]int64, error) {
	rows, err := db.Query(
		`SELECT id, text, kind, salience, confidence, project, source, agent, created, last_used, uses, superseded_by, superseded, pin, commit_sha, uid FROM memories WHERE quarantined = 0 ORDER BY created ASC, id ASC`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []Memory
	gone := map[int64]int64{}
	for rows.Next() {
		var m Memory
		var kind string
		var superseded int64
		if err := rows.Scan(&m.ID, &m.Text, &kind, &m.Salience, &m.Confidence, &m.Project, &m.Source, &m.Agent, &m.Created, &m.LastUsed, &m.Uses, &m.SupersededBy, &superseded, &m.Pin, &m.Commit, &m.Uid); err != nil {
			return nil, nil, err
		}
		m.Kind = Kind(kind)
		if superseded != 0 {
			gone[m.ID] = 0
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	if len(gone) == 0 {
		return out, gone, nil
	}
	logged, err := db.Query(`SELECT mem_id, MIN(ts) FROM memory_log WHERE event = ? GROUP BY mem_id`, EvSuperseded)
	if err != nil {
		return nil, nil, err
	}
	defer logged.Close()
	for logged.Next() {
		var id, ts int64
		if err := logged.Scan(&id, &ts); err != nil {
			return nil, nil, err
		}
		if _, ok := gone[id]; ok {
			gone[id] = ts
		}
	}
	return out, gone, logged.Err()
}

// HasProject reports whether any memory — including a superseded or
// quarantined one — is filed under this exact project name. It is how a caller
// tells "this project has recorded nothing about that" apart from "there is no
// such project", which otherwise produce the same empty result and so the same
// wrong conclusion for the agent reading it.
func HasProject(db *sql.DB, project string) (bool, error) {
	if strings.TrimSpace(project) == "" {
		return false, nil
	}
	var n int
	err := db.QueryRow("SELECT COUNT(*) FROM memories WHERE project = ?", project).Scan(&n)
	return n > 0, err
}

// AllInProject is All narrowed to one project's memories plus the global ones,
// which is what a project-scoped view wants: the work's own facts, and the
// standing truths that apply to every project. An empty project means no
// narrowing at all, so this degrades to All.
func AllInProject(db *sql.DB, project string) ([]Memory, error) {
	if strings.TrimSpace(project) == "" {
		return All(db)
	}
	rows, err := db.Query(
		`SELECT id, text, kind, salience, confidence, project, source, agent, created, last_used, uses, superseded_by, pin, commit_sha, uid
		   FROM memories
		  WHERE superseded = 0 AND quarantined = 0 AND (project = ? OR project = '')
		  ORDER BY salience DESC, created DESC`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		var m Memory
		var kind string
		if err := rows.Scan(&m.ID, &m.Text, &kind, &m.Salience, &m.Confidence, &m.Project, &m.Source, &m.Agent, &m.Created, &m.LastUsed, &m.Uses, &m.SupersededBy, &m.Pin, &m.Commit, &m.Uid); err != nil {
			return nil, err
		}
		m.Kind = Kind(kind)
		out = append(out, m)
	}
	return out, rows.Err()
}

// Fetched is one id asked for by number, and what became of it. An id is
// something an agent copied out of an earlier answer, so the memory may have
// been replaced, queued or excluded since; each of those is a different thing
// to tell the agent, and none of them is the text served as current.
type Fetched struct {
	ID         int64
	Memory     Memory
	Found      bool
	Superseded bool
}

// ByIDs looks up memories by id, in the order asked. Unlike All it reads
// superseded and quarantined rows too, because the caller has to be able to
// say why an id it was given is not being served.
func ByIDs(db *sql.DB, ids []int64) ([]Fetched, error) {
	out := make([]Fetched, 0, len(ids))
	for _, id := range ids {
		f := Fetched{ID: id}
		var m Memory
		var kind string
		var superseded, quarantined int
		err := db.QueryRow(
			`SELECT id, text, kind, salience, confidence, project, source, agent, created, last_used, uses, superseded_by, pin, commit_sha, uid, superseded, quarantined
			   FROM memories WHERE id = ?`, id).Scan(&m.ID, &m.Text, &kind, &m.Salience, &m.Confidence, &m.Project, &m.Source, &m.Agent, &m.Created, &m.LastUsed, &m.Uses, &m.SupersededBy, &m.Pin, &m.Commit, &m.Uid, &superseded, &quarantined)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return nil, err
		default:
			m.Kind = Kind(kind)
			m.Quarantined = quarantined != 0
			f.Memory, f.Found, f.Superseded = m, true, superseded != 0
		}
		out = append(out, f)
	}
	return out, nil
}

// excludeNever drops PinNever memories from a slice that was not already
// filtered at the SQL level — the no-embedding fallback paths, which read
// through All/AllInProject rather than recallScoped. All itself stays
// unfiltered: it also backs the CLI listing, where a user managing what is
// excluded needs to be able to see it.
func excludeNever(mems []Memory) []Memory {
	out := mems[:0]
	for _, m := range mems {
		if m.Pin != PinNever {
			out = append(out, m)
		}
	}
	return out
}

// filterKind is excludeNever's counterpart for Kind: the no-embedding fallback
// paths read through All/AllInProject, which carry every kind, so ordinary
// recall's fallback and RecallProcedures' fallback both need to apply the same
// kind boundary recallScoped enforces at the SQL level on the vector path.
// keep=false drops the named kind (ordinary recall, hiding procedures);
// keep=true keeps only it (RecallProcedures).
func filterKind(mems []Memory, kind Kind, keep bool) []Memory {
	out := mems[:0]
	for _, m := range mems {
		if (m.Kind == kind) == keep {
			out = append(out, m)
		}
	}
	return out
}

// Pinned returns every active PinAlways memory in scope for a project — its
// own plus the global ones, the same scoping AllInProject uses. This is the
// list contextpack must include regardless of relevance score; ranking never
// gets a vote on whether a pinned memory appears; only the budget does, and
// only in the sense of how much of it fits — see spendMemories.
//
// kind != Procedure is not optional here the way it is a design choice
// elsewhere: recallScoped's exclusion only stops a procedure from being
// ranked into the pack, but Pinned is contextpack's separate, unconditional
// path around ranking entirely (see recallScoped's own comment on why no
// special case lives there for PinAlways). Without this line, pinning a
// procedure would be the one way to put instruction-shaped vault content in
// front of a model with no boundary line in sight — the opposite of
// "procedures never enter the pack."
func Pinned(db *sql.DB, project string) ([]Memory, error) {
	q := `SELECT id, text, kind, salience, confidence, project, source, agent, created, last_used, uses, superseded_by, pin, commit_sha, uid
	        FROM memories WHERE superseded = 0 AND quarantined = 0 AND pin = ? AND kind != ?`
	args := []any{PinAlways, string(Procedure)}
	if strings.TrimSpace(project) != "" {
		q += " AND (project = ? OR project = '')"
		args = append(args, project)
	}
	q += " ORDER BY created ASC"
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		var m Memory
		var kind string
		if err := rows.Scan(&m.ID, &m.Text, &kind, &m.Salience, &m.Confidence, &m.Project, &m.Source, &m.Agent, &m.Created, &m.LastUsed, &m.Uses, &m.SupersededBy, &m.Pin, &m.Commit, &m.Uid); err != nil {
			return nil, err
		}
		m.Kind = Kind(kind)
		out = append(out, m)
	}
	return out, rows.Err()
}

func Count(db *sql.DB) (int, error) {
	var n int
	err := db.QueryRow("SELECT COUNT(*) FROM memories").Scan(&n)
	return n, err
}

func Forget(db *sql.DB, id int64) error {
	var k string
	if err := db.QueryRow("SELECT kind FROM memories WHERE id = ?", id).Scan(&k); err != nil {
		if err == sql.ErrNoRows {
			// A DELETE on a missing id would still return nil (zero rows
			// affected is not an error to database/sql), which is how this used
			// to report success on an id nobody ever created — logging a fake
			// "forgotten" line into memory_log along the way. Catching the
			// absence here, before any lock or log write, is what makes the
			// failure visible instead of swallowed.
			return fmt.Errorf("no memory #%d", id)
		}
		return err
	}
	// One lock across both steps, for the reason Store gives: between the
	// delete and the flush the digest still shows the memory, and a stray
	// reconcile in that window would have restored the row the user just
	// forgot — back when the kind file was truth. It no longer is, but the
	// lock still has to cover the delete and the digest refresh as one unit.
	return withKind(db, Kind(k), func() error {
		kind, err := forgetRow(db, id)
		if err != nil {
			return err
		}
		// Forgetting has to reach the file too, or the next import restores it —
		// which makes a failure here worth reporting rather than swallowing.
		return flushLocked(db, kind)
	})
}

// forgetRow is Forget without the file write, for callers that are going to
// write the file themselves once at the end.
//
// importInto's orphan-reaping loop is the one that needs this: it deletes
// every memory whose per-memory file is gone, and flushing inside that loop
// would rewrite the kind digest once per deletion — each time from a
// half-reaped index, and each time over the very files still being read as
// the source of truth.
func forgetRow(db *sql.DB, id int64) (Kind, error) {
	// Snapshot the text into the log first, so the timeline records what was
	// forgotten even though the row is about to vanish.
	// The project comes out in the same snapshot: after the DELETE below there
	// is no row left to ask, and a forgotten memory that drops out of its own
	// project's timeline is the one omission a person would actually notice.
	// uid comes out here too, for the same reason: it is the row's own filename
	// under memories/<kind>/, and there is no row left to ask it from once the
	// DELETE below runs.
	var text, kind, proj, uid string
	db.QueryRow("SELECT text, kind, project, uid FROM memories WHERE id = ?", id).Scan(&text, &kind, &proj, &uid)
	if _, err := db.Exec("DELETE FROM memories WHERE id = ?", id); err != nil {
		return Kind(kind), err
	}
	logEventIn(db, id, EvForgotten, text, 0, proj)
	// Shared by Forget and importInto's orphan-reaping loop — removing the
	// per-memory file here once covers both, instead of each caller
	// remembering to do it.
	//
	// Reported, not swallowed: a failed removal here leaves the row gone from
	// the index but the file still in the vault, which is the index diverging
	// from the truth it is supposed to be a cache of — exactly what a reindex
	// would resurrect the memory from, silently undoing the forget.
	if dir := vaultFor(db); dir != "" {
		if err := removeMemoryFile(db, dir, Kind(kind), uid); err != nil {
			return Kind(kind), err
		}
	}
	return Kind(kind), nil
}

// ForgetBySource removes every memory learned a particular way and reports how
// many went. It returns the count rather than nothing so a caller can tell "I
// removed forty" from "there was nothing there".
//
// This is what makes a bulk seeding reversible. `logos bootstrap` writes several
// memories at once from git history, and a user who dislikes the result should
// not have to forget them one id at a time — nor should they have to guess which
// ids were the machine's and which were theirs. Source is the record of how a
// fact arrived, so it is the honest handle for undoing a whole arrival.
//
// Each row goes through Forget, so the timeline records every removal
// individually and the vault files are flushed. A bulk DELETE would be faster
// and would leave the vault holding notes the database no longer knows about.
func ForgetBySource(db *sql.DB, source string) (int, error) {
	if strings.TrimSpace(source) == "" {
		return 0, fmt.Errorf("no source given")
	}
	rows, err := db.Query("SELECT id FROM memories WHERE source = ?", source)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	var n int
	for _, id := range ids {
		if err := Forget(db, id); err != nil {
			// Report what was already removed alongside the failure: a caller
			// that retries needs to know the operation was partial.
			return n, err
		}
		n++
	}
	return n, nil
}

// Pin marks a memory always-include: a context pack carries it regardless of
// relevance score. For the handful of things that are always worth having on
// hand — the standing instruction, the fact that governs everything else — and
// that a ranking model might otherwise rate as unremarkable on any given query.
func Pin(db *sql.DB, id int64) error { return setPin(db, id, PinAlways, "pinned") }

// Unpin returns a memory to normal ranking, whichever direction it was set —
// pinned or excluded.
func Unpin(db *sql.DB, id int64) error { return setPin(db, id, PinNone, "unpinned") }

// Exclude marks a memory never-include: it is dropped from recall entirely,
// but stays on record rather than being deleted. For the case Forget is too
// blunt for — a memory that is not wrong, just not something that should
// surface (something sensitive, something the user would rather manage by
// hand) — where the honest action is "stop showing me this", not "erase it".
func Exclude(db *sql.DB, id int64) error { return setPin(db, id, PinNever, "excluded") }

// closedVerb is how the log words an exclusion made because a session closed
// the decision, so that it can be told from one the user made.
const closedVerb = "left out, closed by a session"

// ExcludeClosed is Exclude for a decision a session closed.
func ExcludeClosed(db *sql.DB, id int64) error { return setPin(db, id, PinNever, closedVerb) }

// ExcludedAsClosed is whether the last thing to set a memory's pin was
// ExcludeClosed. Only then is the exclusion Logos's to lift: the user's own
// stands until they lift it. Read from the log, which a rebuild restores.
func ExcludedAsClosed(db *sql.DB, id int64) (bool, error) {
	var detail string
	err := db.QueryRow(`SELECT detail FROM memory_log WHERE mem_id = ? AND event = ? AND
		(detail LIKE 'pinned: %' OR detail LIKE 'unpinned: %' OR detail LIKE 'excluded: %' OR detail LIKE ? || ': %')
		ORDER BY ts DESC, id DESC LIMIT 1`, id, EvUpdated, closedVerb).Scan(&detail)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return strings.HasPrefix(detail, closedVerb+": "), err
}

// setPin is Forget's pattern without the delete: snapshot for the log, change
// the row, log the event, flush to the vault so the state survives `rm -rf
// .logos`.
//
// The missing-id case is checked here for the reason Forget gives. Ignoring
// the Scan error reported "Pinned — always included in context packs" for an
// id nobody ever created, and wrote `pinned: id=999` into the vault's
// append-only log with empty text, under the empty kind. An agent that
// mistypes an id, or carries one over from a stale list_memories, was told the
// pin worked and then spent the session wondering why the fact never appeared.
func setPin(db *sql.DB, id int64, pin int, verb string) error {
	var text, kind string
	var superseded int
	var by int64
	if err := db.QueryRow("SELECT text, kind, superseded, superseded_by FROM memories WHERE id = ?", id).Scan(&text, &kind, &superseded, &by); err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("no memory #%d", id)
		}
		return err
	}
	// A superseded memory is history: recall and context packs skip it, so a pin
	// or an exclude on it would report success and change nothing anyone sees.
	if superseded != 0 {
		if by != 0 {
			return fmt.Errorf("memory #%d was superseded by #%d, so %s has no effect on it — use #%d", id, by, verb, by)
		}
		return fmt.Errorf("memory #%d is superseded, so %s has no effect on it", id, verb)
	}
	// The update, the per-memory file and the digest rewrite are one
	// operation, held under one lock — same reason as Store.
	return withKind(db, Kind(kind), func() error {
		if _, err := db.Exec("UPDATE memories SET pin = ? WHERE id = ?", pin, id); err != nil {
			return err
		}
		logEvent(db, id, EvUpdated, verb+": "+text, 0)
		return errors.Join(exportMemoryFile(db, Kind(kind), id), flushLocked(db, Kind(kind)))
	})
}

// Reconfirm records that a memory still holds at commit: `logos review --stale`
// after a person looked at the files that moved since it was written. Its
// drift is measured from there on, so the warning they answered does not come
// back for the same commits. Written through to the memory's file like setPin,
// because a commit kept only in the index would be lost with it and every
// answered warning would return.
func Reconfirm(db *sql.DB, id int64, commit string) error {
	if strings.TrimSpace(commit) == "" {
		return fmt.Errorf("re-confirming needs the commit it holds at")
	}
	var text, kind, was string
	if err := db.QueryRow("SELECT text, kind, commit_sha FROM memories WHERE id = ?", id).Scan(&text, &kind, &was); err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("no memory #%d", id)
		}
		return err
	}
	return withKind(db, Kind(kind), func() error {
		// The file is written from the row, so the row changes first — and
		// changes back if the file could not be written, so the index never
		// holds a re-confirm the vault does not, and the event is logged only
		// once both do.
		if _, err := db.Exec("UPDATE memories SET commit_sha = ? WHERE id = ?", commit, id); err != nil {
			return err
		}
		if err := exportMemoryFile(db, Kind(kind), id); err != nil {
			if _, rerr := db.Exec("UPDATE memories SET commit_sha = ? WHERE id = ?", was, id); rerr != nil {
				return fmt.Errorf("writing memory #%d's file: %w; and the index now says re-confirmed at %s: %v", id, err, commit, rerr)
			}
			return fmt.Errorf("writing memory #%d's file: %w", id, err)
		}
		logEvent(db, id, EvUpdated, "re-confirmed at "+commit+": "+text, 0)
		return flushLocked(db, Kind(kind))
	})
}

// --- vector helpers (shared shape with the index) ---

func cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func floatsToBlob(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return b
}

func blobToFloats(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v
}

func sortByScore(m []Memory) {
	for i := 1; i < len(m); i++ {
		for j := i; j > 0 && m[j].Score > m[j-1].Score; j-- {
			m[j], m[j-1] = m[j-1], m[j]
		}
	}
}

// boolToInt matches the rest of the package's raw-SQL style, which spells
// every other flag column (superseded, and every literal written into it) as
// a plain 0/1 rather than relying on the driver's bool coercion.
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ContestedNow is contestedMemory for a memory already stored: whether its
// text contradicts another memory, by text alone. The review switch asks it at
// the moment it would accept, not only when the proposal arrived, because a
// memory pinned or stored since can be the one it now disputes.
func ContestedNow(db *sql.DB, id int64, text string) (int64, bool) {
	other, _, ok := contestedMemory(db, nil, text)
	return other, ok && other != id
}

// MarkDrift sets Drift on each memory recorded at a commit of the repository
// at dir whose named files have changed since. The same measurement, and the
// same "may", as a ruling's (deadend.MarkDrift): a memory written in another
// repository, or before commits were recorded, is left alone.
func MarkDrift(mems []Memory, dir string) {
	a := gitstate.NewAnchors(dir)
	if a == nil {
		return
	}
	for i := range mems {
		if d, ok := a.Since(mems[i].Commit, mems[i].Text); ok {
			mems[i].Drift = &d
		}
	}
}

// DriftNote is the clause a surface appends to a drifted memory's line, or "".
func (m Memory) DriftNote() string {
	if m.Drift == nil {
		return ""
	}
	return " — ⚠ " + m.Drift.Note()
}
