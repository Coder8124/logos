package main

import (
	"bufio"
	"database/sql"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Coder8124/logos/internal/activity"
	"github.com/Coder8124/logos/internal/advice"
	"github.com/Coder8124/logos/internal/auto"
	"github.com/Coder8124/logos/internal/claims"
	"github.com/Coder8124/logos/internal/contextpack"
	"github.com/Coder8124/logos/internal/entries"
	"github.com/Coder8124/logos/internal/exclude"
	"github.com/Coder8124/logos/internal/ingest"
	"github.com/Coder8124/logos/internal/memory"
	"github.com/Coder8124/logos/internal/ops"
	"github.com/Coder8124/logos/internal/provider"
	"github.com/Coder8124/logos/internal/router"
	"github.com/Coder8124/logos/internal/secret"
	"github.com/Coder8124/logos/internal/secretary"
	"github.com/Coder8124/logos/internal/session"
	"github.com/Coder8124/logos/internal/text"
)

// The continuity commands, mirroring the MCP tools of the same names.
//
// They exist so the handoff can be driven and inspected without an MCP host in
// the loop. A tool that can only be exercised through Claude Desktop is a tool
// whose failures are someone else's bug report.

// runNote appends a working note: cheap, uncommitted, the working tree.
func runNote(args []string) (err error) {
	// One argument is the note, and the project is the directory you are
	// standing in — `logos resume`'s own empty-state message says to run
	// `logos note <project> "..."`, having worked the project out from the cwd
	// in order to print that line. Two or more keeps the older reading, where
	// the first names the project explicitly.
	//
	// LOGOS_NOTE_IF_UNCOMMITTED is for the SessionEnd hook, which notes every
	// session end. Written after a checkpoint, that note reopened a "not yet
	// checkpointed" section under a good handoff; written by every session that
	// never checkpointed, it stacked identical lines. So it lands only when work
	// is already open, and not when the last open note says the same thing.
	// An environment variable rather than a flag because the hook may resolve
	// an older logos, which would file a flag it does not know as the project.
	ifUncommitted := os.Getenv("LOGOS_NOTE_IF_UNCOMMITTED") == "1"
	// Both hook switches mean the session-end hook is asking, and a repository
	// that ran `logos deny` was promised it would not: no note, no checkpoint,
	// not a word. A note typed by hand is still taken.
	if (ifUncommitted || os.Getenv("LOGOS_AUTO_CHECKPOINT") == "1") && deniedHere() {
		return nil
	}
	// --at comes before the note's words — `logos note --at T "..."` or
	// `logos note <project> --at T "..."` — and nowhere else, so a note typed
	// unquoted that mentions the flag (`logos note brain fixed the --at
	// parser`) is refused rather than losing two of its words to a date.
	var at int64
	for i, a := range args {
		if a != "--at" {
			continue
		}
		if i > 1 {
			return fmt.Errorf("--at goes before the note's text: logos note [project] --at <time> <what you did>; nothing was noted")
		}
		if i+1 >= len(args) {
			return fmt.Errorf("--at needs a value: %s", atUsage)
		}
		if at, err = parseAt(args[i+1], time.Now()); err != nil {
			return err
		}
		args = append(append([]string{}, args[:i]...), args[i+2:]...)
		break
	}
	var project, text string
	switch {
	case len(args) >= 2:
		project, text = args[0], strings.Join(args[1:], " ")
	case len(args) == 1:
		project, text = projectHere(), args[0]
	}
	if text == "" || project == "" {
		return fmt.Errorf("usage: logos note [project] [--at <time>] <what you did>")
	}
	// LOGOS_AUTO_CHECKPOINT is the SessionEnd hook asking, with its payload on
	// stdin, for a labelled checkpoint when the session did work and never
	// checkpointed it: a note says only that work was left open, and the next
	// session started with none of what it was. An environment variable for
	// the same reason as LOGOS_NOTE_IF_UNCOMMITTED. Only with a payload piped
	// in: the variable left set in a shell would otherwise hang on the terminal.
	//
	// The checkpoint switch off leaves the plain note below, which is what this
	// hook did before it wrote checkpoints.
	//
	// The "may have avoided" receipt comes from the same payload and is said
	// whatever the switch, after the line the hook sorts its outcome by. It is
	// worked out last, so a slow one cannot spend the hook's seconds before
	// the checkpoint is written, and only when the end succeeded: the hook
	// says it only then, and one recorded in the ledger but never said is
	// one the next end of this session thinks it already said.
	var raw []byte
	if os.Getenv("LOGOS_AUTO_CHECKPOINT") == "1" && stdinIsPiped() {
		if raw, err = io.ReadAll(io.LimitReader(os.Stdin, 4<<20)); err != nil {
			return err
		}
		defer func() {
			if err == nil {
				fmt.Print(sessionReceipt(vaultPath(), project, raw))
			}
		}()
	}
	if raw != nil && auto.On(vaultPath(), auto.Checkpoint) {
		c, err := autoCheckpoint(vaultPath(), project, raw)
		if why, ok := exclude.IsSkipped(err); ok {
			var k exclude.Skips
			k.Add(why)
			fmt.Printf("%s — nothing recorded\n", k.Line())
			return nil
		}
		// Logged as well as printed: this prints into a terminal that is
		// closing, and the next resume is the first place anyone will read it.
		if err != nil {
			logAuto(auto.Entry{Switch: auto.Checkpoint, Project: project, Failed: err.Error()})
			return fmt.Errorf("auto checkpoint: %w", err)
		}
		if c != nil {
			fmt.Printf("auto-checkpointed — %s (%s)\n", c.Slug, session.AutoLabel)
			if said := secret.Summary(c.Redactions); said != "" {
				fmt.Println(said + ".")
			}
			logAuto(auto.Entry{Switch: auto.Checkpoint, Project: project, N: 1})
			return nil
		}
	}

	ix, err := openEvents()
	if err != nil {
		return err
	}
	defer ix.Close()
	if err := session.Init(ix.DB); err != nil {
		return err
	}
	if ifUncommitted {
		open, err := session.Uncommitted(ix.DB, project)
		if err != nil {
			return err
		}
		if len(open) == 0 {
			fmt.Printf("skipped — nothing on %s is waiting for a checkpoint.\n", project)
			return nil
		}
		if open[len(open)-1].Text == session.NoteText(text) {
			fmt.Println("skipped — the last uncommitted note already says this.")
			return nil
		}
	}
	add := func() (session.Note, error) { return session.AddNote(ix.DB, project, agentName(), text) }
	if at != 0 {
		add = func() (session.Note, error) { return session.AddNoteAt(ix.DB, project, agentName(), text, at) }
	}
	n, err := add()
	if err != nil {
		return err
	}
	fmt.Println("noted — uncommitted until you checkpoint." + datedSuffix(at))
	if said := secret.Summary(n.Redactions); said != "" {
		fmt.Println(said + ".")
	}
	return nil
}

// runCheckpoint commits the session to the vault. Sections come from flags, or
// from stdin as a markdown document when piped — an agent writing a checkpoint
// has prose, not a shell-quoting problem.
func runCheckpoint(args []string) error {
	project, rest := projectArg(args)
	if project == "" {
		return fmt.Errorf("usage: logos checkpoint [project] [--task ...] [--intent ...] [--next ...] " +
			"[--decided ...] [--failed ...] [--verified ...] [--blocker ...] [--ran ...] " +
			"[--question ...] [--update ...] [--file ...] [--handoff <agent>] [--host-session <id>] [--at <time>]\n" +
			"       ...or pipe a markdown checkpoint on stdin")
	}
	c := &session.Checkpoint{Project: project, Agent: agentName()}

	for i := 0; i < len(rest); i++ {
		val := func() string {
			if i+1 < len(rest) {
				i++
				return rest[i]
			}
			return ""
		}
		switch rest[i] {
		case "--task":
			c.Task = val()
		case "--intent", "--why":
			c.Intent = val()
		case "--state":
			c.State = val()
		case "--next":
			c.Next = val()
		case "--decided":
			c.Decisions = append(c.Decisions, val())
		case "--failed":
			c.Failed = append(c.Failed, val())
		case "--verified":
			c.Verified = append(c.Verified, val())
		case "--blocker":
			c.Blockers = append(c.Blockers, val())
		case "--ran":
			c.Commands = append(c.Commands, val())
		case "--question":
			c.Questions = append(c.Questions, val())
		case "--update":
			c.Updates = append(c.Updates, val())
		case "--file":
			c.Files = append(c.Files, val())
		case "--handoff", "--to":
			c.HandoffTo = val()
		case "--agent":
			c.Agent = val()
		case "--host-session":
			c.HostSession = strings.TrimSpace(val())
		case "--at":
			ts, err := parseAt(val(), time.Now())
			if err != nil {
				return err
			}
			c.TS = ts
		default:
			return fmt.Errorf("unknown flag %q", rest[i])
		}
	}

	// Piped input fills whatever the flags left blank, so the two ways of
	// writing a checkpoint compose instead of competing.
	// Only when flags were given does a silent pipe get passed over: without
	// them stdin is the whole checkpoint, and a slow writer is worth waiting for.
	if stdinIsPiped() {
		raw, err := "", error(nil)
		if len(rest) == 0 {
			raw, err = readAll(os.Stdin)
		} else {
			var spoke bool
			raw, spoke, err = readAllUnlessSilent(os.Stdin, stdinGrace)
			if !spoke {
				fmt.Printf("stdin was open but sent nothing in %v — wrote the checkpoint from the flags alone.\n", stdinGrace)
			}
		}
		if err != nil {
			return err
		}
		if strings.TrimSpace(raw) != "" {
			merge(c, session.ParseCheckpoint(raw))
		}
	}

	ix, err := openEvents()
	if err != nil {
		return err
	}
	defer ix.Close()
	if err := session.Init(ix.DB); err != nil {
		return err
	}
	// Before the placeholders go: a leaked tag can hide one, and move one.
	repaired := c.Repair()
	var dropped int
	c.Failed, dropped = session.DropPlaceholders(c.Failed)
	// A dated checkpoint (--at) describes a moment that has passed; read before
	// Commit, which stamps the time on an undated one.
	dated := c.TS != 0
	// Read before the commit, so the history is what came before this checkpoint
	// — for a dated one, only what came before its date, or the advice below
	// compares it with work that happened after it.
	earlier, _ := session.History(ix.Vault, c.Project, session.IntentDepth)
	if dated {
		earlier = slices.DeleteFunc(earlier, func(p session.Checkpoint) bool { return p.TS > c.TS })
	}
	// Before the commit: once this checkpoint is in the new folder, nothing
	// finds the old one any more. Split covers a folder an auto record already
	// took over, which nobody has been told about yet. The name is kept as
	// given because Commit rewrites c.Project to its folder.
	named, stranded := c.Project, session.Stranded(ix.Vault, c.Project)
	if stranded == "" {
		stranded = session.Split(ix.Vault, c.Project)
	}
	// The conversation this checkpoint belongs to, so its lines can be walked
	// back to the transcript turns they came from. A flag or LOGOS_HOST_SESSION
	// names it; otherwise it is read from the activity log the host's own hooks
	// wrote, as the MCP checkpoint does. Not for a dated checkpoint: the
	// transcript now says nothing about where that moment's lines came from.
	var turnsNote string
	if !dated {
		if c.HostSession == "" {
			c.HostSession = strings.TrimSpace(os.Getenv("LOGOS_HOST_SESSION"))
		}
		if c.HostSession == "" {
			c.HostSession = activity.HostSessionFor(ix.Vault, c.Project, c.Agent)
		}
		turnsNote = ingest.StampTurns(ix.Vault, c, c.Agent)
	}
	ingest.CheckWords(ix.Vault, c, c.Agent)
	// Before the commit, so the mark is in the file and not only on stdout,
	// and after CheckWords, which takes quotes off the lines the mark repeats.
	// Not for a dated checkpoint: the activity log is what this machine ran
	// lately, which says nothing about whether a claim from then was run then.
	var claimed claims.Report
	var claimErr error
	if !dated {
		claimed, claimErr = claims.Check(ix.Vault, c.Project, c.Verified)
		c.Unseen = claimed.Unseen
	}
	if err := session.Commit(ix.DB, ix.Vault, c); err != nil {
		return err
	}
	written := "checkpoint written: " + c.Slug + ".md"
	if dated {
		written += "." + datedSuffix(c.TS)
	}
	fmt.Println(written)
	if dated && len(c.Verified) > 0 {
		fmt.Println("--verified was not checked against the activity log: it records what ran lately, not on the date given.")
	}
	if said := ingest.SpanReceipt(ix.Vault, *c); said != "" {
		fmt.Println(said)
	}
	if turnsNote != "" {
		fmt.Printf("No transcript turn count was recorded, so these lines cannot be walked back to the conversation: %s\n", turnsNote)
	}
	if said := secret.Summary(c.Redactions); said != "" {
		fmt.Println(said + ".")
	}
	if stranded != "" {
		fmt.Println(session.SplitNotice(named, stranded))
	}
	for _, said := range advice.Checkpoint(*c, earlier, repaired, dropped, advice.CLI) {
		fmt.Println(said)
	}
	said, asked := advice.Claims(*c, claimed, advice.CLI)
	for _, line := range said {
		fmt.Println(line)
	}
	if claimErr != nil {
		fmt.Printf("--verified was not checked against the activity log: %v\n", claimErr)
	}
	if asked {
		if err := claims.MarkQuestioned(ix.Vault, c.Project, claimed.Session); err != nil {
			fmt.Printf("the question was not marked in the activity log, so it may be asked again: %v\n", err)
		}
	}
	// After the checkpoint is on disk, so the decision it just recorded counts.
	// A failure here leaves the checkpoint saved, and is said as such.
	if err := memory.Init(ix.DB); err != nil {
		fmt.Fprintf(os.Stderr, "logos: the checkpoint is saved, but its decisions could not be promoted: %v\n", err)
	} else {
		promoted, err := ops.PromoteDecisions(ix.DB, ix.Vault, c.Project)
		if said := ops.PromotionReceipt(promoted); said != "" {
			fmt.Println(said)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "logos: the checkpoint is saved, but promoting its decisions failed: %v\n", err)
		}
		// No offers for a dated checkpoint: it is about a moment that has
		// passed, and what stands now is not a question for it.
		for _, said := range ops.UpdatesReceipt(ix.DB, ix.Vault, *c, earlier, !dated, advice.CLI.Updates) {
			fmt.Println(said)
		}
	}
	// Deliberately not "run `logos index` to make it searchable" any more. That
	// was true about general retrieval and misleading about the thing the user
	// just did: resume reads this file off disk, so the handoff already works.
	// Reading it as "your checkpoint is not finished yet" sent people to a
	// command they did not need.
	// A dated checkpoint older than the newest one is history filed in place,
	// not where work left off; saying resume picks it up would be false.
	if latest, _ := session.Latest(ix.Vault, c.Project); latest != nil && latest.Slug != c.Slug {
		fmt.Printf("filed in the history before %s, which is still where `logos resume` starts.\n", latest.Slug)
		return nil
	}
	fmt.Println("`logos resume` picks it up now — indexing only affects wider search.")
	return nil
}

// runResume prints where the last agent stopped, followed by full context.
func runResume(args []string) error {
	asJSON, args := jsonFlag(args)
	project, rest := projectArg(args)
	if project == "" {
		return fmt.Errorf("usage: logos resume [project [conversation]] [--budget <tokens>] [--since day|week|month|quarter|year|all] [--json]")
	}
	// What resume says besides the pack. In JSON it becomes the block's notes
	// and errors rather than lines around a document a parser cannot skip.
	var notes []string
	say := func(text string) {
		if !asJSON {
			fmt.Print(text)
		} else if t := strings.TrimSpace(text); t != "" {
			notes = append(notes, t)
		}
	}
	budget := 0
	since := ""
	// Words after the project that are not a flag or a flag's value name one
	// conversation in it. Joined, so an intent can be matched as typed —
	// `logos resume shop fix the auth redirect` — without quoting.
	var named []string
	for i := 0; i < len(rest); i++ {
		switch a := rest[i]; {
		case a == "--budget" || a == "-b":
			if i+1 < len(rest) && !isFlagToken(rest[i+1]) {
				budget, _ = strconv.Atoi(rest[i+1])
				i++
			}
		case a == "--since":
			if i+1 < len(rest) && !isFlagToken(rest[i+1]) {
				since = rest[i+1]
				i++
			}
		case !isFlagToken(a):
			named = append(named, a)
		}
	}
	conversation := strings.Join(named, " ")

	ix, err := openEvents()
	if err != nil {
		return err
	}
	defer ix.Close()
	for _, init := range []func() error{
		func() error { return memory.Init(ix.DB) },
		func() error { return session.Init(ix.DB) },
		func() error { return secretary.Init(ix.DB) },
	} {
		if err := init(); err != nil {
			return err
		}
	}

	// A host session id, not a project: Claude Code's hook session_id, a
	// transcript's own s.ID, or anything `host_session:` was ever written
	// with. Checked before treating the argument as a project name, because
	// resuming "this exact conversation, wherever it worked" is a different
	// question from "this project's latest" and the two arguments do not
	// collide in practice — a project name is never a host's session id.
	//
	// Only checked when project does not already name a real project: that
	// lookup is one ReadDir, so it is cheap, and it is also the exact
	// condition the comment above already claims must hold. Without it,
	// `logos resume <project>` — the hook's own call on every session start,
	// the single most frequent path in the whole binary — read and parsed
	// every checkpoint in the vault before ever reaching the project it was
	// actually given.
	known, _ := session.Projects(ix.Vault)
	isProject := false
	for _, p := range known {
		if p == project {
			isProject = true
			break
		}
	}
	if !isProject {
		if chain, err := session.ByHostSession(ix.Vault, project); err == nil && len(chain) > 0 {
			if asJSON {
				return printSessionChainJSON(project, chain)
			}
			printSessionChain(project, chain)
			return nil
		}
	}

	// Resume is the one command that must never need a model: the checkpoint it
	// reads is markdown in the vault, and an agent picking up someone else's work
	// on a machine with no runtime is exactly the case this exists for.
	rt, err := openRouterOptional()
	if err != nil {
		return err
	}
	var embed *provider.Provider
	var model string
	// LOGOS_EMBED=off is how the SessionStart hook keeps resume inside its
	// timeout; see plugin/hooks/session-start.sh.
	if _, ok := embedModel(); rt != nil && ok {
		model, _ = rt.Model(router.T0)
		embed = rt.Local()
	}

	// Before the pack, so a session that ended without a checkpoint is in the
	// handoff it is missing from. The SessionStart hook runs this command, so
	// every Claude Code session start sweeps too.
	sweep := func() {
		if auto.On(ix.Vault, auto.Checkpoint) {
			say(ingest.ResumeSweep(ix.Vault, project, time.Now()))
		}
	}
	sweep()

	// Nobody named a project and this folder has no checkpoint: ask, rather
	// than answer "nothing recorded" to someone in the wrong directory. After
	// the sweep, which may have just written this folder's first one. A name
	// in LOGOS_PROJECT was given on purpose, so it is not questioned.
	typed := len(args) > 0 && !isFlagToken(args[0])
	if !typed && conversation == "" && os.Getenv("LOGOS_PROJECT") == "" && pickerAllowed(asJSON) {
		last, err := session.Latest(ix.Vault, project)
		if err != nil {
			return err
		}
		convs, err := session.Conversations(ix.Vault, project)
		if err != nil {
			return err
		}
		if last == nil && len(convs) == 0 {
			others, err := otherProjects(ix.Vault, project)
			var chosen *session.RecentProject
			ok := true
			if err == nil && len(others) > 0 {
				chosen, ok, err = chooseResumeProject(project, others)
			}
			switch {
			case err != nil:
				fmt.Fprintf(os.Stderr, "logos: could not show the project picker (%v) — resuming %s\n", err, project)
			case !ok:
				cancelledPick()
				return nil
			case chosen != nil:
				fmt.Printf("Resuming %s, not %s.", chosen.Name, project)
				if dir := projectFolder(*chosen); dir != "" {
					fmt.Printf(" Its folder is %s.", redactHome(dir))
				}
				fmt.Print("\n\n")
				project = chosen.Name
				sweep()
			}
		}
	}

	// One conversation rather than the whole project: named on the command
	// line, or chosen in the picker when a person ran this at a terminal.
	// After the sweep, so a conversation that ended without a checkpoint is
	// there to choose; before the pack, which is the answer to a different
	// question ("what does this project know").
	if conversation != "" || pickerAllowed(asJSON) {
		convs, err := session.Conversations(ix.Vault, project)
		if err != nil {
			return err
		}
		var chosen *session.Conversation
		var agent *launcher
		switch {
		case conversation != "":
			c, candidates, err := session.FindConversation(convs, conversation)
			if err != nil {
				if asJSON {
					return printConversationMissJSON(project, conversation, candidates, notes, err)
				}
				if len(candidates) > 0 {
					fmt.Printf("%d conversations in %s match %q:\n\n", len(candidates), project, conversation)
					for _, cand := range candidates {
						fmt.Println("  " + session.ConversationLine(cand))
					}
					fmt.Println("\nNothing resumed. Name one by its id: logos resume " + project + " <id>")
				}
				return err
			}
			chosen = c
		case len(convs) > 0:
			c, l, ok, err := chooseResume(project, convs)
			switch {
			case err != nil:
				// A terminal that refused raw mode is no reason to resume
				// nothing: fall back to what this command always did, and
				// say why the picker did not appear.
				fmt.Fprintf(os.Stderr, "logos: could not show the conversation picker (%v) — resuming the whole project\n", err)
			case !ok:
				cancelledPick()
				return nil
			}
			chosen, agent = c, l
		}
		if agent != nil {
			return launchAgent(*agent, ix.Vault, project, chosen.ID)
		}
		if chosen != nil {
			if asJSON {
				return printConversationJSON(project, *chosen, notes)
			}
			fmt.Print(entries.RenderConversation(ix.DB, ix.Vault, project, *chosen))
			fmt.Printf("\n_Read from %s._\n", ix.Vault)
			return nil
		}
	}

	say(ops.RunAutoReview(ix.DB, ix.Vault, project))
	say(ops.AutoLead(ix.Vault, project))

	pack, err := contextpack.Build(ix, embed, model, contextpack.Request{
		Task: "resume work on " + project, Hint: project, Dir: dirFor(project), Agent: agentName(), Budget: budget, Since: contextpack.Since(since),
	})
	if err != nil {
		return err
	}
	if asJSON {
		if n := ingestPendingCount(ix.Vault); n > 0 {
			notes = append(notes, fmt.Sprintf("%d ingested candidate%s pending review — logos review --candidates", n, pluralS(n)))
		}
		line, failed := awaitingReview(ix.DB)
		if line != "" {
			notes = append(notes, line)
		}
		out := newPackJSON(&pack, project, notes)
		out.Outcome.Errors = failed
		out.Outcome.Settle()
		if !pack.Empty() {
			ledgerPack(ix.Vault, "cli:resume", project, pack)
		}
		return printJSON(out)
	}
	if pack.Empty() {
		printNothingToResume(ix.Vault, project)
		printAwaitingReview(ix.DB)
		return nil
	}
	fmt.Print(pack.Render())
	ledgerPack(ix.Vault, "cli:resume", project, pack)
	// Which vault this came out of. A host config pins the MCP server with
	// LOGOS_VAULT; the SessionStart hook inherits no such variable and falls to
	// the recorded pointer, so the same session can restore from one vault and
	// checkpoint into another, each side silently consistent with itself.
	fmt.Printf("\n_Read from %s._\n", ix.Vault)
	if pack.Checkpoint == nil {
		fmt.Println("\n(no checkpoint yet for this project — this is context, not a handoff)")
	}
	if n := ingestPendingCount(ix.Vault); n > 0 {
		fmt.Printf("\n%d ingested candidate%s pending review — logos review --candidates\n", n, pluralS(n))
	}
	printAwaitingReview(ix.DB)
	return nil
}

// printSessionChain renders every checkpoint one host conversation produced,
// oldest first, so resuming by session id reads as the whole arc rather than
// whatever the most recent checkpoint alone would say.
func printSessionChain(hostSession string, chain []session.Checkpoint) {
	fmt.Printf("# Resuming host session %s — %d checkpoint%s\n\n", hostSession, len(chain), pluralS(len(chain)))
	for i, c := range chain {
		fmt.Printf("## %d. %s (%s)\n\n", i+1, c.Slug, time.Unix(c.TS, 0).Format(time.RFC3339))
		if c.Task != "" {
			fmt.Printf("**Task:** %s\n\n", c.Task)
		}
		if c.State != "" {
			fmt.Printf("**State:** %s\n\n", c.State)
		}
		if c.Next != "" {
			fmt.Printf("**Next:** %s\n\n", c.Next)
		}
	}
}

// printAwaitingReview names the memories agents proposed that the user has not
// reviewed. Resume is what the SessionStart hook injects, and quarantine only
// works if the user hears there is something to say yes to; otherwise the
// queue was mentioned by doctor alone, which nobody runs to start work.
func printAwaitingReview(db *sql.DB) {
	line, failed := awaitingReview(db)
	for _, f := range failed {
		fmt.Printf("\n(%s)\n", f)
	}
	if line != "" {
		fmt.Println("\n" + line)
	}
}

// awaitingReview is printAwaitingReview's line, and what stopped it being
// counted, for a caller that reports the two apart.
func awaitingReview(db *sql.DB) (line string, failed []string) {
	n, err := memory.PendingCount(db)
	if err != nil {
		return "", []string{fmt.Sprintf("could not count the memories waiting for review: %v", err)}
	}
	done, err := ops.AutoAcceptedSinceReview(db)
	if err != nil {
		failed = append(failed, fmt.Sprintf("could not count the memories accepted automatically: %v", err))
	}
	return ops.QueueLine(n, done, "logos", ops.Plain), failed
}

// printNothingToResume replaces the empty context pack for the one caller that
// is often a person rather than an agent.
//
// `logos resume <project>` is the first command SETUP.md tells a new user to
// run, and on a vault with nothing in it the pack renders a heading, a
// provenance disclaimer, a "Nothing recorded" section and a token budget —
// every part of which is addressed to a model. A person reads that as the tool
// failing. The two facts worth having are whether the vault is empty or the
// name simply did not match, and either way what to type next.
func printNothingToResume(vaultDir, project string) {
	// A pending ingest queue is still worth surfacing even when the pack is
	// empty — otherwise ingesting into a fresh vault and then resuming shows
	// nothing at all, which reads as the candidates having been lost.
	defer func() {
		if n := ingestPendingCount(vaultDir); n > 0 {
			fmt.Printf("\n%d ingested candidate%s pending review — logos review --candidates\n", n, pluralS(n))
		}
	}()

	// Scopes: the names printed here are the ones the user is about to type
	// back, so a scope written from a worktree has to be among them.
	known, _ := session.Scopes(vaultDir)
	if len(known) > 0 {
		fmt.Printf("nothing recorded for %q in %s.\n\n", project, vaultDir)
		fmt.Printf("projects with checkpoints: %s\n", strings.Join(known, ", "))
		// "Say so" is the right last word for a name with no record near it,
		// and the wrong one for "Saathi backend" when saathi holds the work:
		// an agent that obeys it reports nothing one word from the answer.
		if near := session.NameInside(project, known); near != "" {
			fmt.Printf("\ndid you mean %s? — logos resume %s\n", near, near)
			fmt.Printf("\n(nothing is filed under %q itself; the record is probably under %s — resume that before reporting nothing)\n", project, near)
			return
		}
		fmt.Println("\n(no record bearing on this project — say so rather than inferring an answer)")
		return
	}
	fmt.Printf("nothing recorded yet — %s has no checkpoints.\n", vaultDir)
	fmt.Println("\nstart one, and the next agent picks it up from here:")
	fmt.Printf("  logos note %s \"what you just did\"\n", project)
	fmt.Printf("  logos checkpoint %s --next \"what comes next\"\n", project)
	fmt.Println("\n(no record bearing on this project — say so rather than inferring an answer)")
}

// runSessionLog shows the checkpoint history for a project: the commit log.
// --close <id> is the other half: resolving one entry the "abandoned" list
// below names, rather than only being told about it.
func runSessionLog(args []string) error {
	project, _ := projectArg(args)
	if project == "" {
		return fmt.Errorf("usage: logos show --history [project] [--close <session-id>]")
	}

	if id := flagStr(args, "--close", ""); id != "" {
		return runCloseAbandoned(project, id)
	}

	ix, err := openEvents()
	if err != nil {
		return err
	}
	defer ix.Close()
	if err := session.Init(ix.DB); err != nil {
		return err
	}

	hist, err := session.History(ix.Vault, project, 20)
	if err != nil {
		return err
	}
	if len(hist) == 0 {
		fmt.Printf("no checkpoints for %s yet.\n", project)
	}
	for _, c := range hist {
		who := c.Agent
		if who == "" {
			who = "agent"
		}
		fmt.Printf("%s  %s\n", c.Session, who)
		if c.Task != "" {
			fmt.Printf("    %s\n", oneLineOf(c.Task))
		}
		if c.Next != "" {
			fmt.Printf("    next: %s\n", oneLineOf(c.Next))
		}
		if c.HandoffTo != "" {
			fmt.Printf("    handed off to %s\n", c.HandoffTo)
		}
		if c.AutoClosed {
			fmt.Printf("    (auto-closed — not a real handoff)\n")
		}
		if c.Auto {
			fmt.Printf("    (%s)\n", session.AutoLabel)
		}
	}

	if notes, err := session.Uncommitted(ix.DB, project); err == nil && len(notes) > 0 {
		fmt.Printf("\nuncommitted (%d):\n", len(notes))
		for _, n := range notes {
			fmt.Printf("    %s\n", oneLineOf(n.Text))
		}
	}

	// Uncommitted notes alone do not say whether the session behind them is
	// still live or simply dead. This is the difference: a session silent past
	// AbandonAfter is not "in progress", it is work nobody is coming back to
	// unless someone is told about it.
	if abandoned, err := session.FindAbandonedInProject(ix.DB, project, session.AbandonAfter); err == nil && len(abandoned) > 0 {
		fmt.Printf("\nabandoned (%d) — opened, never checkpointed:\n", len(abandoned))
		for _, a := range abandoned {
			who := a.Agent
			if who == "" {
				who = "agent"
			}
			fmt.Printf("    %s by %s, silent %s, %d note(s)\n",
				a.Session, who, roughAge(a.LastActivity), a.Notes)
		}
	}
	return nil
}

// runCloseAbandoned resolves one session the "abandoned" list above named,
// rather than leaving it as a standing signal nobody acts on. project is
// currently unused by session.CloseAbandoned itself — the session id alone is
// enough to find it — but required on this command line anyway, so a person
// closing one has to have just seen it in the same project's listing rather
// than pasting an id copied from somewhere else.
func runCloseAbandoned(project, id string) error {
	ix, err := openEvents()
	if err != nil {
		return err
	}
	defer ix.Close()
	if err := session.Init(ix.DB); err != nil {
		return err
	}

	c, err := session.CloseAbandoned(ix.DB, ix.Vault, id)
	if err != nil {
		return err
	}
	if c.Project != project {
		fmt.Printf("note: session %s belongs to %s, not %s — closed anyway.\n", id, c.Project, project)
	}
	fmt.Printf("closed %s: checkpoint written to %s.md, marked auto_closed.\n", id, c.Slug)
	return nil
}

// merge fills empty fields of dst from src. Flags win over piped input because
// the flag was typed more recently and more deliberately.
func merge(dst *session.Checkpoint, src session.Checkpoint) {
	if dst.Task == "" {
		dst.Task = src.Task
	}
	if dst.Intent == "" {
		dst.Intent = src.Intent
	}
	if dst.State == "" {
		dst.State = src.State
	}
	if dst.Next == "" {
		dst.Next = src.Next
	}
	if len(dst.Decisions) == 0 {
		dst.Decisions = src.Decisions
	}
	if len(dst.Failed) == 0 {
		dst.Failed = src.Failed
	}
	if len(dst.Verified) == 0 {
		dst.Verified = src.Verified
	}
	if len(dst.Blockers) == 0 {
		dst.Blockers = src.Blockers
	}
	if len(dst.Updates) == 0 {
		dst.Updates = src.Updates
	}
	if len(dst.Commands) == 0 {
		dst.Commands = src.Commands
	}
	if len(dst.Questions) == 0 {
		dst.Questions = src.Questions
	}
	if len(dst.Files) == 0 {
		dst.Files = src.Files
	}
	if dst.HandoffTo == "" {
		dst.HandoffTo = src.HandoffTo
	}
}

// agentName identifies who is checkpointing. LOGOS_AGENT lets a wrapper script
// or an MCP host say which tool it is, so a handoff names a real counterpart
// rather than "agent".
func agentName() string {
	if a := strings.TrimSpace(os.Getenv("LOGOS_AGENT")); a != "" {
		return a
	}
	return "cli"
}

func stdinIsPiped() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice == 0
}

// stdinGrace is how long a checkpoint that already has its flags waits for
// piped input to start. An agent's shell tool or a background job can hand
// the command a pipe whose writer never sends and never closes, and reading it
// to EOF hung the checkpoint forever — with the session's handoff unwritten.
// A real pipe (echo, a heredoc, cat) starts within milliseconds.
var stdinGrace = 2 * time.Second

// readAllUnlessSilent reads r to EOF once its first byte (or EOF) arrives
// within wait. spoke is false when nothing did; the read is then abandoned,
// its goroutine left blocked until the process exits.
func readAllUnlessSilent(r io.Reader, wait time.Duration) (raw string, spoke bool, err error) {
	type result struct {
		raw string
		err error
	}
	started := make(chan struct{})
	done := make(chan result, 1)
	go func() {
		br := bufio.NewReader(r)
		_, err := br.Peek(1)
		close(started)
		if err != nil {
			if err == io.EOF {
				err = nil
			}
			done <- result{"", err}
			return
		}
		s, err := readAll(br)
		done <- result{s, err}
	}()
	select {
	case <-started:
	case <-time.After(wait):
		return "", false, nil
	}
	res := <-done
	return res.raw, true, res.err
}

func readAll(f io.Reader) (string, error) {
	var b strings.Builder
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	for sc.Scan() {
		b.WriteString(sc.Text())
		b.WriteByte('\n')
	}
	return b.String(), sc.Err()
}

func oneLineOf(s string) string {
	return text.Ellipsize(strings.Join(strings.Fields(s), " "), 90)
}
