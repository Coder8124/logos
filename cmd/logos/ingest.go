package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Coder8124/logos/internal/auto"
	"github.com/Coder8124/logos/internal/exclude"
	"github.com/Coder8124/logos/internal/index"
	"github.com/Coder8124/logos/internal/ingest"
	"github.com/Coder8124/logos/internal/session"
	"github.com/Coder8124/logos/internal/text"
	"github.com/Coder8124/logos/internal/transcript"
	"github.com/Coder8124/logos/internal/vault"
)

// runIngest is `logos ingest`: read other coding agents' transcripts on this
// machine and turn each into a checkpoint *candidate* in the vault. It never
// replays a transcript. It writes a distillate plus a pointer back to the
// source, and keeps a redacted copy of the transcript in the vault unless
// keeping is turned off (--no-keep-transcripts, or `logos config auto config
// archive off`; see ingest.KeepsTranscripts). See internal/ingest.
func runIngest(args []string) error {
	if len(args) >= 1 && args[0] == "review" {
		return runIngestReview(args[1:])
	}
	if len(args) >= 1 && args[0] == "status" {
		return runIngestStatus()
	}
	if len(args) >= 1 && args[0] == "archive" {
		return runIngestArchive(args[1:])
	}

	dryRun := hasFlag(args, "--dry-run")
	allProjects := hasFlag(args, "--all-projects")
	assumeYes := hasFlag(args, "--yes")
	keepOn, keepOff := hasFlag(args, "--keep-transcripts"), hasFlag(args, "--no-keep-transcripts")
	harness := flagStr(args, "--harness", "")
	explicit := flagStr(args, "--path", "")

	rest := positionals(args, "--dry-run", "--all-projects", "--yes", "--keep-transcripts", "--no-keep-transcripts")
	rest = dropFlag(dropFlag(dropFlag(rest, "--harness"), "--path"), "--project")
	// --project too, as every other import source spells it: left in the
	// words, the flag itself was taken for the project and matched nothing.
	wantProject := strings.TrimSpace(flagStr(args, "--project", ""))
	if wantProject == "" && len(rest) > 0 {
		wantProject = rest[0]
	}

	v := vaultPath()
	if _, err := os.Stat(v); err != nil {
		return missingVaultError(v)
	}

	// Reading transcripts is consent-gated: they routinely hold pasted secrets
	// and customer data the user never meant to persist anywhere. --dry-run
	// writes nothing to the vault, so it needs no grant.
	if !dryRun {
		if err := ensureIngestConsent(v, assumeYes); err != nil {
			return err
		}
	}
	// The setting is changed only by a run that names it, and a dry run
	// changes nothing — including this.
	switch {
	case keepOn && keepOff:
		return fmt.Errorf("--keep-transcripts and --no-keep-transcripts contradict each other; pass one")
	case (keepOn || keepOff) && dryRun:
		return fmt.Errorf("--dry-run changes nothing, so it cannot turn keeping transcripts on or off; run without --dry-run")
	case keepOn || keepOff:
		changed, err := ingest.SetKeepTranscripts(v, keepOn, time.Now())
		if err != nil {
			return fmt.Errorf("changing whether harvests keep transcripts: %w", err)
		}
		switch {
		case changed && keepOn:
			fmt.Println(ingest.KeepTranscriptsWarning(v))
		case changed:
			fmt.Println("Harvests no longer keep a copy of the transcript; copies already in the vault stay where they are.")
		}
	}
	keep := !dryRun && ingest.KeepsTranscripts(v)

	sessions, readErrs, excluded, err := collectSessions(harness, explicit)
	if err != nil {
		return err
	}

	// Announce what was read and what was skipped, with numbers (invariant 3).
	read, queued, skippedDup, skippedProj, redacted := 0, 0, 0, 0, 0
	harvestOnly := 0
	archived, unchanged := 0, 0
	var archivedBytes int64
	var maskedSecrets, keptPrivate, replacedRaw int
	noticed := false
	// Grouped by reason: a machine with two hundred Cursor chats would
	// otherwise print the same sentence two hundred times, and a list nobody
	// reads is as quiet as no list. Counted, so the total still adds up.
	notArchived := map[string]int{}
	var notArchivedOrder []string
	// One example per reason, so a failure that needs a path to act on (a
	// permission, a full disk) still names one.
	notArchivedEg := map[string]error{}
	var ix *index.Index
	for _, s := range sessions {
		read++
		c := ingest.Harvest(s)
		if !allProjects && wantProject != "" && !projectMatches(c.Project, wantProject) {
			skippedProj++
			continue
		}
		if dryRun {
			fmt.Printf("  would ingest  %s  %s session %s  (%d turns, %d cmds, %d files)\n",
				orUnattributed(c.Project), c.Harness, shortID(c.SessionID), c.TurnCount, len(c.Commands), len(c.Files))
			queued++
			continue
		}
		// Archived before the candidate is written (vault before cache, and
		// the copy before the note that points at its source): a crash between
		// the two leaves a copy with no candidate, which the next harvest
		// queues, rather than a candidate whose transcript was never kept.
		// Distillation still reads the host's file; the copy is the record of
		// it, read by `logos transcript`.
		var ar ingest.Archived
		if keep {
			ar = ingest.ArchiveTranscript(v, c)
			if !noticed && ar.Err == nil {
				noticed = true
				if msg := ingest.ArchiveNotice(v); msg != "" {
					fmt.Println(msg)
				}
			}
		}
		switch {
		case !keep:
		case ar.Err != nil:
			why := fmt.Sprintf("%s: %s", c.Harness, ar.Why)
			if notArchived[why] == 0 {
				notArchivedOrder = append(notArchivedOrder, why)
				notArchivedEg[why] = ar.Err
			}
			notArchived[why]++
		case ar.Unchanged:
			unchanged++
		default:
			archived++
			archivedBytes += ar.Bytes
			maskedSecrets += ar.Secrets
			keptPrivate += ar.Private
			how := ingest.Size(ar.Bytes)
			switch {
			case ar.Raw:
				how = "raw, " + how
			case ar.Replaced:
				how += ", replaced the earlier raw copy"
				replacedRaw++
			}
			fmt.Printf("  archived  %s  %s  (%s)\n", orUnattributed(c.Project), ar.Path, how)
		}
		res, err := ingest.Put(v, c)
		if err != nil {
			return fmt.Errorf("writing candidate for %s session %s: %w", c.Harness, c.SessionID, err)
		}
		if !res.Written {
			skippedDup++
			continue
		}
		queued++
		if c.Tier == ingest.TierHarvest || c.Tier == "" {
			harvestOnly++
		}
		fmt.Printf("  queued  %s  %s\n", orUnattributed(c.Project), res.Path)
		if len(res.Redactions) > 0 {
			redacted += len(res.Redactions)
			for _, r := range res.Redactions {
				fmt.Printf("    redacted  %s: %s\n", r.Field, r.Reason)
			}
		}
		if ix == nil {
			if ix, err = openEvents(); err != nil {
				return err
			}
			defer ix.Close()
		}
	}

	for _, e := range readErrs {
		// Named and skipped, never swallowed (invariant 4).
		fmt.Printf("  skipped  %s\n", e)
	}
	for _, why := range notArchivedOrder {
		fmt.Printf("  not archived  %d transcript(s) — %s\n    e.g. %v\n", notArchived[why], why, notArchivedEg[why])
	}

	if ix != nil {
		rep, err := ix.Sync()
		if err != nil {
			return fmt.Errorf("candidates written to the vault but the index did not refresh: %w", err)
		}
		announceRerooted(os.Stdout, rep, ix.Vault)
	}

	if excluded.N() > 0 {
		fmt.Printf("\n%s — `logos exclude --list` shows why\n", excluded.Line())
	}
	switch {
	case dryRun:
		fmt.Printf("\n%d transcript(s) read · %d would be queued · %d skipped (other project) · %d unreadable · nothing written\n",
			read, queued, skippedProj, len(readErrs))
	default:
		fmt.Printf("\n%d transcript(s) read · %d queued · %d already ingested · %d skipped (other project) · %d unreadable\n",
			read, queued, skippedDup, skippedProj, len(readErrs))
		if redacted > 0 {
			fmt.Printf("%d secret-shaped token(s) redacted before writing\n", redacted)
		}
		if n := archived + unchanged + countOf(notArchived); n > 0 {
			fmt.Printf("%d transcript(s) archived into the vault (%s) · %d already archived, unchanged · %d not archived\n",
				archived, ingest.Size(archivedBytes), unchanged, countOf(notArchived))
			if archived > 0 && maskedSecrets+keptPrivate > 0 || replacedRaw > 0 {
				fmt.Printf("%d secret(s) and %d <private> span(s) masked in the copies · %d earlier raw copies replaced\n",
					maskedSecrets, keptPrivate, replacedRaw)
			}
		}
		if queued > 0 {
			fmt.Println("review them:  logos review --candidates")
		}
		// #114: the command harvests and stops. Saying only "queued" let users
		// read these as finished work and wait; the judgement fields — verified,
		// failed, blockers, next — are the reason to ingest at all and are empty
		// until an agent distils. Said with the count, per invariant 3.
		if harvestOnly > 0 {
			fmt.Printf("\n%d of %d are harvests: files touched, commands run, turn counts.\n", harvestOnly, queued)
			fmt.Println("The judgement fields (verified, failed, blockers, next) are empty until an")
			fmt.Println("agent distils them — ask one connected to logos to run ingest_distil.")
			// #115: distillation re-reads the source, which logos does not own.
			fmt.Println("Distilling re-reads the original transcript, so it has to still be on")
			fmt.Println("disk — distil before anything deletes or rotates them.")
		}
	}
	return nil
}

func runIngestReview(args []string) error {
	v := vaultPath()
	if _, err := os.Stat(v); err != nil {
		return missingVaultError(v)
	}

	if ref := flagStr(args, "--promote", ""); ref != "" {
		return ingestDecide(v, ref, true)
	}
	if ref := flagStr(args, "--reject", ""); ref != "" {
		return ingestDecide(v, ref, false)
	}

	pending, skipped := ingest.Pending(v)
	// A candidate file we could not read is named with a count, never dropped in
	// silence (invariants 3 and 4).
	if len(skipped) > 0 {
		fmt.Printf("%d candidate file(s) skipped:\n", len(skipped))
		for _, s := range skipped {
			fmt.Printf("  %s\n", s)
		}
		fmt.Println()
	}
	if len(pending) == 0 {
		fmt.Println("no ingested candidates pending review")
		return nil
	}
	fmt.Printf("%d candidate(s) pending review:\n\n", len(pending))
	for _, c := range pending {
		fmt.Printf("  %s  %s session %s\n", orUnattributed(c.Project), c.Harness, shortID(c.SessionID))
		fmt.Printf("      %d turns · %d commands · %d files", c.TurnCount, len(c.Commands), len(c.Files))
		if c.Skipped > 0 {
			fmt.Printf(" · %d unparsed lines", c.Skipped)
		}
		fmt.Printf(" · %s\n", c.Tier)
		fmt.Printf("      promote:  logos review --candidates --promote %s\n\n", shortID(c.SessionID))
	}
	return nil
}

func ingestDecide(v, ref string, promote bool) error {
	c, abs, ok, err := ingest.Find(v, ref)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no candidate matches %q — run `logos review --candidates` for the list", ref)
	}
	if !promote {
		if err := ingest.Reject(abs, c); err != nil {
			return err
		}
		fmt.Printf("rejected %s session %s — it will not be offered again\n", c.Harness, shortID(c.SessionID))
		return nil
	}

	ix, err := openEvents()
	if err != nil {
		return err
	}
	defer ix.Close()
	if err := session.Init(ix.DB); err != nil {
		return err
	}
	cp, err := ingest.Promote(ix.DB, v, c, abs)
	// Promote returns a non-nil cp with a non-nil err when the checkpoint was
	// durably written but flipping the candidate's status failed. Discarding cp
	// here would hide a real promotion (invariant 3) and leave the candidate
	// pending, so the next review re-offers it and writes a duplicate checkpoint.
	if cp == nil {
		return err
	}
	fmt.Printf("promoted to checkpoint: %s.md\n", cp.Slug)
	fmt.Printf("`logos resume %s` picks it up now\n", cp.Project)
	rep, syncErr := ix.Sync()
	if syncErr != nil {
		return fmt.Errorf("checkpoint %s written but the index did not refresh: %w", cp.Slug, syncErr)
	}
	announceRerooted(os.Stdout, rep, ix.Vault)
	if err != nil {
		fmt.Printf("warning: %v\n", err)
		fmt.Printf("         run `logos review --candidates --reject %s` or it is offered again\n", shortID(c.SessionID))
	}
	return nil
}

// collectSessions reads every discoverable transcript, or one explicit file.
// The second return is the list of per-file skip reasons — reported, not
// swallowed.
//
// The exclusion check runs before each file is opened: an excluded session is
// counted and never read, so its text cannot reach a candidate or an archive.
func collectSessions(harness, explicit string) ([]*transcript.Session, []string, exclude.Skips, error) {
	var excluded exclude.Skips
	vaultDir := vaultPath()
	// skip reports whether the file is excluded, counting it when it is.
	// The list is loaded once for the whole scan, not once per transcript.
	rules, _ := exclude.Load(vaultDir)
	skip := func(p string) bool {
		if why := rules.CheckFile(p); why != "" {
			excluded.Add(why)
			return true
		}
		return false
	}
	// afterRead is the second look, once the session says where and when it
	// really ran: the file's name and last write were all the first look had,
	// and a pause is judged on the session's own span. A session refused here
	// is counted as a skip and never reaches a candidate or an archive.
	afterRead := func(s *transcript.Session) bool {
		if why := rules.Check(exclude.SubjectOf(s)); why != "" {
			excluded.Add(why)
			return true
		}
		return false
	}
	if explicit != "" {
		if harness == "" {
			return nil, nil, excluded, fmt.Errorf("--path needs --harness to say how to read the file")
		}
		if skip(explicit) {
			return nil, nil, excluded, nil
		}
		s, err := transcript.ReadFile(harness, explicit)
		if err != nil {
			return nil, []string{err.Error()}, excluded, nil
		}
		if afterRead(s) {
			return nil, nil, excluded, nil
		}
		return []*transcript.Session{s}, nil, excluded, nil
	}

	harnesses := transcript.Harnesses()
	if harness != "" {
		harnesses = []string{harness}
	}

	var out []*transcript.Session
	var skips []string
	for _, h := range harnesses {
		paths, err := transcript.Sessions(h)
		if err != nil {
			// A harness with no directory / no txcript is only worth naming when
			// the user asked for it by name; otherwise it is just noise.
			if harness != "" {
				skips = append(skips, err.Error())
			}
			continue
		}
		for _, p := range paths {
			if skip(p) {
				continue
			}
			s, err := transcript.ReadFile(h, p)
			if err != nil {
				skips = append(skips, fmt.Sprintf("%s: %s: %v", h, filepath.Base(p), err))
				continue
			}
			if afterRead(s) {
				continue
			}
			out = append(out, s)
		}
	}
	// Ended is 0 for a transcript with no timestamped final turn, and 0 > 0 is
	// false for every pair, so the sort fell back to read order — the same list
	// printed differently run to run. Started and then the file path break the
	// tie deterministically.
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Ended != b.Ended {
			return a.Ended > b.Ended
		}
		if a.Started != b.Started {
			return a.Started > b.Started
		}
		return a.Path < b.Path
	})
	return out, skips, excluded, nil
}

// --- consent marker ---------------------------------------------------------

type ingestConsent struct {
	Granted string `json:"granted"` // RFC3339
}

func ingestConsentPath(vaultDir string) string {
	return ingest.ConsentPath(vaultDir)
}

// ensureIngestConsent records, once per machine, that the user agreed to let
// ingest read other agents' transcript files. The marker lives in .logos/ (not
// the vault proper) — like the web-bridge pairing token, it is machine-local
// state, not something the vault-is-truth rebuild promise covers. Deleting it
// just means being asked again.
func ensureIngestConsent(vaultDir string, assumeYes bool) error {
	p := ingestConsentPath(vaultDir)
	if b, err := os.ReadFile(p); err == nil {
		var c ingestConsent
		if json.Unmarshal(b, &c) == nil && c.Granted != "" {
			return nil
		}
	}

	if !assumeYes {
		fmt.Println("`logos import --from transcripts` reads other coding agents' session transcripts from disk")
		fmt.Println("(Claude Code under ~/.claude/projects, Codex under ~/.codex/sessions, and")
		fmt.Println("others via txcript). A checkpoint candidate is written to the vault, and a copy")
		fmt.Println("of each transcript is kept beside it with secrets and <private> spans masked")
		fmt.Println("(`logos config auto config archive off` stops the copy; `redact off` keeps it")
		fmt.Println("raw). This is asked once.")
		// Through the prompts' shared reader: reached from the import menu,
		// a reader of its own would lose a y typed right after the Enter.
		if !confirmNo("\nallow ingest to read transcripts on this machine?") {
			return fmt.Errorf("ingest needs consent to read transcripts; not granted")
		}
	}

	b, err := json.MarshalIndent(ingestConsent{Granted: time.Now().UTC().Format(time.RFC3339)}, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding ingest consent: %w", err)
	}
	if err := vault.WriteAtomic(p, b); err != nil {
		return fmt.Errorf("recording ingest consent: %w", err)
	}
	fmt.Println("consent recorded in .logos/ingest-consent.json")
	// Granted by reading the wording that says transcripts are kept, so the
	// one-time notice has nothing left to tell this user. --yes never showed
	// the wording, so it still gets the notice on the first archive.
	if assumeYes {
		return nil
	}
	if err := auto.MarkSaid(vaultDir, ingest.ArchiveNoticeTopic); err != nil {
		fmt.Fprintf(os.Stderr, "logos: could not record that keeping transcripts was said: %v\n", err)
	}
	return nil
}

// --- small helpers ---------------------------------------------------------

// positionals returns args with the named boolean flags removed, so the
// remaining non-flag words are the command's positionals.
func positionals(args []string, boolFlags ...string) []string {
	out := make([]string, 0, len(args))
	skip := map[string]bool{}
	for _, f := range boolFlags {
		skip[f] = true
	}
	for _, a := range args {
		if skip[a] {
			continue
		}
		out = append(out, a)
	}
	return out
}

// sameProject compares two spellings as the vault files them, so a project
// named from its checkpoints (my-app) finds the work another tool recorded
// under its folder's name (My App).
func sameProject(a, b string) bool {
	return strings.EqualFold(a, b) || (session.SafeScope(a) != "" && session.SafeScope(a) == session.SafeScope(b))
}

func projectMatches(candidate, want string) bool {
	if candidate == "" {
		return false
	}
	return sameProject(candidate, want) || sameProject(filepath.Base(candidate), want)
}

func orUnattributed(p string) string {
	if strings.TrimSpace(p) == "" {
		return "(unattributed)"
	}
	return p
}

func shortID(id string) string {
	return text.Truncate(id, 12)
}

// ingestPendingCount is used by `logos resume` to mention the queue. A read
// failure is not worth surfacing there — the dedicated command will report it.
func ingestPendingCount(vaultDir string) int {
	pending, _ := ingest.Pending(vaultDir)
	return len(pending)
}

// runIngestStatus answers "am I done?" before the transcripts go.
//
// #115: distillation re-reads the source transcript, which logos deliberately
// does not own — it holds pasted secrets and dead-end reasoning the user never
// meant to persist. That design is right and it means the window to upgrade a
// harvest closes on a date somebody else picks. This is the only place that says
// how much is still upgradable while the answer can still be acted on.
func runIngestStatus() error {
	v := vaultPath()
	if _, err := os.Stat(v); err != nil {
		return missingVaultError(v)
	}

	all, skipped := ingest.All(v)
	// Named with a count, never dropped in silence (invariants 3 and 4).
	if len(skipped) > 0 {
		fmt.Printf("%d candidate file(s) skipped:\n", len(skipped))
		for _, s := range skipped {
			fmt.Printf("  %s\n", s)
		}
		fmt.Println()
	}
	if len(all) == 0 {
		fmt.Printf("no ingested candidates in %s\n", v)
		return nil
	}

	harvest, distilled, stranded, held := 0, 0, 0, 0
	damaged := 0
	for _, c := range all {
		// A candidate whose frontmatter or timestamps would not read back is
		// kept in the queue rather than dropped, which is right — but it then
		// looks exactly like a healthy one, and promote dates its checkpoint
		// from an unreadable stamp as though the session happened today. Said
		// with a count (invariant 3).
		if c.FrontmatterUnreadable || c.TimestampUnreadable {
			damaged++
		}
		if c.Tier == ingest.TierDistilled {
			distilled++
			continue
		}
		harvest++
		// Only a harvest is waiting on its source; a distilled candidate has
		// already taken what it needed.
		if c.Source == "" {
			stranded++
			continue
		}
		// txcript re-reads these by session id from the harness's own
		// storage; there is no file to stat, and stat-ing the string counted
		// every opencode, amp and grok harvest as lost (#180).
		if transcript.IsTxcriptSource(c.Source) {
			held++
			continue
		}
		// Not the raw string: Cursor names a session as <storage file>#<chat
		// id>, and stat-ing that reported every Cursor candidate as deleted
		// while its database sat untouched.
		if _, err := os.Stat(transcript.SourceFile(c.Source)); err != nil {
			stranded++
		}
	}

	fmt.Printf("%d candidate(s) in %s\n", len(all), v)
	fmt.Printf("  %d distilled  ·  %d harvest\n", distilled, harvest)
	if harvest-held > 0 {
		fmt.Printf("  %d of the %d harvests still have their source transcript on disk\n", harvest-stranded-held, harvest-held)
	}
	if held > 0 {
		fmt.Printf("  %d harvest(s) are held by txcript, which re-reads them from their harness by session id\n", held)
	}
	if damaged > 0 {
		fmt.Printf("\n%d candidate(s) have frontmatter or a timestamp that cannot be read back.\n", damaged)
		fmt.Println("They are still in the queue, but a session date logos cannot read is a date")
		fmt.Println("it will not carry: promoting one files a chat from months ago as though the")
		fmt.Println("work happened today. Re-run `logos import --from transcripts` for those sessions to rewrite them.")
	}
	if stranded > 0 {
		fmt.Printf("\n%d can no longer be distilled: the transcript they cite is gone, so the\n", stranded)
		fmt.Println("judgement fields stay empty and the provenance line cites a file nobody")
		fmt.Println("can produce. Promote or reject them on what they already record.")
	}
	if harvest-stranded > 0 {
		fmt.Printf("\nDistil the remaining %d before anything deletes or rotates the transcripts:\n", harvest-stranded)
		fmt.Println("ask an agent connected to logos to run ingest_distil.")
		// The user rarely controls that date. Offer the one thing they do
		// control before it passes, not after.
		fmt.Println("To keep the window open past that, `logos import --from transcripts archive <dir>` copies the")
		fmt.Println("transcripts somewhere you choose and repoints the candidates at the copies.")
	}
	return nil
}

// runIngestArchive is `logos ingest archive <dir>`: copy the transcripts the
// queue still cites into a directory the user names, and repoint the candidates
// at the copies.
//
// #115: logos deliberately does not own these files — they hold pasted secrets
// and dead-end reasoning nobody meant to persist, which is why they are never
// copied into the vault. That leaves distillation and provenance depending on a
// file somebody else can delete on a date the user knows in advance. The
// directory is an argument rather than a default because where those secrets
// come to rest is the user's decision and their corp's policy, not ours.
func runIngestArchive(args []string) error {
	dest := ""
	if pos := positionals(args); len(pos) > 0 {
		dest = pos[0]
	}
	// A flag is never the destination. `logos ingest archive --help` used to
	// create a directory called "--help" and copy raw transcripts into it, and
	// so did any typo.
	if strings.HasPrefix(dest, "-") {
		return fmt.Errorf("%s is a flag, not a directory — logos import --from transcripts archive takes the directory to copy the transcripts into: logos import --from transcripts archive ~/transcripts-backup", dest)
	}
	if dest == "" {
		return fmt.Errorf("logos import --from transcripts archive needs a directory to copy the transcripts into: logos import --from transcripts archive ~/transcripts-backup")
	}

	v := vaultPath()
	if _, err := os.Stat(v); err != nil {
		return missingVaultError(v)
	}

	res, problems, err := ingest.Archive(v, expandHome(dest))
	if err != nil {
		return err
	}
	// Named with a count before the good news: the transcripts that are already
	// gone are the reason to run this, and burying them under a success line is
	// the failure invariant 4 exists for.
	if len(problems) > 0 {
		fmt.Printf("%d problem(s) archiving:\n", len(problems))
		for _, p := range problems {
			fmt.Printf("  %s\n", p)
		}
		fmt.Println()
	}
	fmt.Printf("%d transcript(s) copied to %s (%d KB)\n", res.Copied, res.Dir, (res.Bytes+1023)/1024)
	fmt.Printf("%d candidate(s) now cite the archive", res.Repointed)
	if res.Already > 0 {
		fmt.Printf(", %d already did", res.Already)
	}
	fmt.Println(".")
	if res.Missing > 0 {
		fmt.Printf("\n%d transcript(s) were already gone, so those candidates can no longer be\n", res.Missing)
		fmt.Println("distilled; they keep citing where the transcript used to be.")
	}
	if res.Failed > 0 {
		// Told apart from the gone ones on purpose: these files are still
		// there, so the answer is to fix what stopped the read and run this
		// again, not to give the candidate up.
		fmt.Printf("\n%d transcript(s) are still there but could not be read — fix the problem\n", res.Failed)
		fmt.Println("named above and run this again; those candidates can still be distilled.")
	}
	if res.Copied > 0 {
		fmt.Println("\nThese are raw transcripts: they can hold anything that was pasted into a")
		fmt.Println("session. Store them the way you would store the originals.")
	}
	return nil
}

func countOf(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}
