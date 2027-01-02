package session

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/Coder8124/logos/internal/gitstate"
	"github.com/Coder8124/logos/internal/vault"
)

// AutoLabel is what an auto checkpoint says about itself, in the file and
// wherever it is shown.
const AutoLabel = "auto — not written by an agent, unverified"

// ActivityLogState is what an auto record built from the activity log said
// before it named the session it came from. The sweep still matches it, by
// time, so records written before that are not recorded a second time.
const ActivityLogState = "Built from the activity log when the session ended without a checkpoint."

// ActivityLogStateFor is the provenance of an auto record built from the
// activity log of host session id. The id in parentheses is how the sweep
// knows that session's transcript was recorded, in the same shape the
// transcript-built record uses.
func ActivityLogStateFor(id string) string {
	return fmt.Sprintf("Built from the activity log (%s) when the session ended without a checkpoint.", id)
}

// WriteAuto writes a checkpoint for a session that ended without one, from what
// the host recorded it doing. The caller fills Task, Files and Commands; this
// marks it Auto and leaves every field that would be a claim empty.
//
// Only the file is written. Commit closes the project's open sessions and folds
// every open session's notes in, which is right for an agent vouching for its
// own work and wrong for a record nobody reviewed: another agent still working
// in the project would have its notes swept into an unverified checkpoint and
// its session closed under it. Notes left open stay listed as uncommitted
// beneath this checkpoint instead.
func WriteAuto(vaultDir string, c Checkpoint) (Checkpoint, error) {
	if safeScope(c.Project) == "" {
		return Checkpoint{}, fmt.Errorf("an auto checkpoint needs a project")
	}
	// History is looked up under the name as given: once normalised, a name
	// with a symbol no longer finds the folder 0.5.6 filed it under, and the
	// record lost its link to the checkpoint before it.
	asGiven := c.Project
	c.Project = safeScope(c.Project)
	if c.Agent == "" {
		c.Agent = "agent"
	}
	c.Auto = true
	c.Intent, c.Decisions, c.Failed, c.Verified, c.Blockers, c.Questions, c.Updates, c.Next = "", nil, nil, nil, nil, nil, nil, ""
	c.Words, c.Doubted = nil, nil
	c.Inferred = nil
	// Kept when the caller set one: an auto checkpoint can be built from the
	// activity log or from the host's own transcript, and which it was is the
	// one thing a reader needs to weigh a record nobody reviewed.
	if c.State == "" {
		c.State = ActivityLogState
	}
	// A caller's own time means a session that ended earlier, recorded late.
	// The repository now is not the repository that session left, so no git
	// state is read for it; and what it follows is the checkpoint before it,
	// not the newest one.
	past := c.TS != 0
	if !past {
		c.TS = time.Now().Unix()
	}
	if c.Git.Empty() && !past {
		c.Git = gitstate.Read(workingDir())
	}

	var follows string
	if past {
		history, err := History(vaultDir, asGiven, 0)
		if err != nil {
			return Checkpoint{}, err
		}
		for _, h := range history {
			if h.TS < c.TS {
				follows = h.Session
				break
			}
		}
	} else if prev, _ := Latest(vaultDir, asGiven); prev != nil {
		follows = prev.Session
	}
	// Chosen, created and written under one lock (convo-folders), because
	// NameConvoFolders renames bare folders under the same lock: a rename
	// landing between the choice and the mkdir resurrected a bare folder beside
	// the slugged one, and two first checkpoints of one id with different tasks
	// each saw no folder and made two. Held through the write, not just the
	// mkdir, because the placeholder claimCheckpoint leaves is renamed over
	// there and a folder moved before that would be recreated bare.
	g, err := lockConvoFolders(vaultDir)
	if err != nil {
		return Checkpoint{}, err
	}
	defer g.Unlock()
	convo := convoFolderFor(filepath.Join(vaultDir, CheckpointDir, filepath.FromSlash(c.Project)), c)
	id, path, err := claimCheckpoint(vaultDir, c.Project, c.Agent, idFor(c.Agent, time.Unix(c.TS, 0)), convo)
	if err != nil {
		return Checkpoint{}, err
	}
	c.Session = id
	c.Slug = filepath.ToSlash(filepath.Join(CheckpointDir, c.Project, ConvosDir, convo, id))
	if err := vault.WriteAtomic(path, []byte(c.Markdown(follows))); err != nil {
		return Checkpoint{}, err
	}
	return c, nil
}

// GrowAuto rewrites the auto record old with what its session has done since,
// in the same file under the same id, and returns it as written.
//
// A session can outlive its record: a window left idle long enough to be swept
// and then used again, or a host resumed on the transcript it had already
// written. A second record would list the first one's work again beside it,
// and ignoring the rest would lose it, which is the thing the record is for.
// The file stays where it is so whatever already links to it still finds it.
//
// The file is read again first, and anything no longer marked auto is left
// alone: a person may have made it their own since, and a mechanical list must
// never be written over what somebody reviewed.
func GrowAuto(vaultDir string, old, c Checkpoint) (Checkpoint, error) {
	if old.Slug == "" {
		return Checkpoint{}, fmt.Errorf("an auto record to grow needs the file it was read from")
	}
	g, err := lockAutoRecords(vaultDir)
	if err != nil {
		return Checkpoint{}, err
	}
	defer g.Unlock()
	// Resolved by stem, not assumed at the literal slug: a concurrent `logos
	// index` run can re-file this exact record between the caller reading it
	// and this lock being acquired, and a miss here must not read as "the
	// record is gone" when it only moved.
	path, err := ResolvePath(vaultDir, old.Slug)
	if err != nil {
		return Checkpoint{}, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Checkpoint{}, err
	}
	onDisk := ParseCheckpoint(string(raw))
	if !onDisk.Auto {
		return Checkpoint{}, fmt.Errorf("%s is no longer an auto record, so it was not rewritten", old.Slug)
	}
	// An agent's distillation of the session so far is kept. Its citations
	// are turn numbers into the same transcript, which only grew at the end,
	// so every one still points at what it named — and it was paid for. Its
	// own Turns says how far it read, so resume offers what came after.
	c.Inferred = onDisk.Inferred
	c.Project, c.Session, c.Slug, c.Git = old.Project, old.Session, old.Slug, old.Git
	if c.Agent == "" {
		c.Agent = old.Agent
	}
	c.Auto = true
	c.Intent, c.Decisions, c.Failed, c.Verified, c.Blockers, c.Questions, c.Updates, c.Next = "", nil, nil, nil, nil, nil, nil, ""
	c.Words, c.Doubted = nil, nil
	if c.TS == 0 {
		c.TS = time.Now().Unix()
	}
	var follows string
	if m := followsLink.FindStringSubmatch(string(raw)); m != nil {
		follows = m[1]
	}
	if err := vault.WriteAtomic(path, []byte(c.Markdown(follows))); err != nil {
		return Checkpoint{}, err
	}
	return c, nil
}

// followsLink is how Markdown writes the chain backwards; a rewrite keeps it.
var followsLink = regexp.MustCompile(`pred: follows, obj: "\[\[([^\]]+)\]\]"`)

// InferAuto writes an agent's distillation of an auto record's transcript into
// that record, in place, and returns it as written. The file is read again
// first for the same reason GrowAuto reads it: a record somebody has since made
// their own is theirs, and a reading of the transcript must not be written into
// what they reviewed. Only the vault is written; the caller reindexes.
//
// in.Turns is how much of the transcript the reading covered. A record that
// has since grown or been rewritten is refused rather than written: the
// reading would be stored as covering work it never saw.
func InferAuto(vaultDir, slug string, in Inference) (Checkpoint, error) {
	g, err := lockAutoRecords(vaultDir)
	if err != nil {
		return Checkpoint{}, err
	}
	defer g.Unlock()
	// Resolved by stem for the same reason GrowAuto's read is: slug is
	// whatever ingest_harvest handed back, which can be a citation stored
	// before this record was last re-filed.
	path, err := ResolvePath(vaultDir, slug)
	if err != nil {
		return Checkpoint{}, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Checkpoint{}, err
	}
	c := ParseCheckpoint(string(raw))
	if !c.Auto {
		return Checkpoint{}, fmt.Errorf("%s is not an auto record, so nothing was inferred into it", slug)
	}
	if in.Turns != c.Turns {
		return Checkpoint{}, fmt.Errorf("%s now covers %d transcript turns, not the %d that were read — nothing was written; harvest it again", slug, c.Turns, in.Turns)
	}
	if in.At == 0 {
		in.At = time.Now().Unix()
	}
	c.Inferred = &in
	c.Slug = slug
	var follows string
	if m := followsLink.FindStringSubmatch(string(raw)); m != nil {
		follows = m[1]
	}
	if err := vault.WriteAtomic(path, []byte(c.Markdown(follows))); err != nil {
		return Checkpoint{}, err
	}
	return c, nil
}

// lockAutoRecords serialises rewrites of auto records across processes. The
// sweep grows a record from one server while an agent distils it through
// another, and both read the whole file and write it back: without the lock
// the later write drops the earlier one, and its caller was already told it
// landed.
func lockAutoRecords(vaultDir string) (*vault.Guard, error) {
	return vault.Lock(vaultDir, "auto-records")
}
