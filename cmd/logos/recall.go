package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/Coder8124/logos/internal/ingest"
	"github.com/Coder8124/logos/internal/ops"
	"github.com/Coder8124/logos/internal/provider"
	"github.com/Coder8124/logos/internal/scope"
	"github.com/Coder8124/logos/internal/untrusted"
)

// recallCmd is the MCP recall tool from a shell. `logos search` reaches
// memories too, but ranked among notes and without the review queue's report,
// so a person checking what an agent will be told had no way to see it.
func recallCmd(args []string) error {
	asJSON, args := jsonFlag(args)
	if err := checkCommandFlags("recall", args); err != nil {
		return err
	}
	query := strings.TrimSpace(strings.Join(dropFlag(dropFlag(positionals(args, "--all-projects", "--transcripts"), "--project"), "--limit"), " "))
	if query == "" {
		return fmt.Errorf("usage: logos memory recall <query> [--project <name>] [--all-projects] [--limit N] [--transcripts] [--json]")
	}
	if hasFlag(args, "--transcripts") {
		// Explicit only: archived transcripts are never searched by a plain
		// recall, a resume or a context.
		proj := ""
		if !hasFlag(args, "--all-projects") {
			proj = scope.NormalizeArg(flagStr(args, "--project", ""))
		}
		hits, searched, skipped := ingest.SearchTranscripts(vaultPath(), proj, query, flagInt(args, "--limit", 5))
		if asJSON {
			if hits == nil {
				hits = []ingest.TranscriptHit{}
			}
			if skipped == nil {
				skipped = []string{}
			}
			return printJSON(map[string]any{"query": query, "searched": searched, "skipped": skipped, "hits": hits})
		}
		fmt.Print(ingest.RenderHits(query, hits, searched, skipped))
		return nil
	}
	project := ""
	if !hasFlag(args, "--all-projects") {
		project = scope.NormalizeArg(flagStr(args, "--project", ""))
		if project == "" {
			project = projectHere()
		}
	}
	ix, err := openIndex()
	if err != nil {
		return err
	}
	defer ix.Close()
	var embed *provider.Provider
	model, embedOn := embedModel()
	if embedOn {
		if p, perr := findProvider(); perr == nil {
			embed = p
		} else {
			fmt.Fprintln(os.Stderr, "· no model runtime — recalling by keyword")
		}
	}
	r, err := ops.Recall(ix.DB, ops.RecallQuery{
		Query: query, Limit: flagInt(args, "--limit", 5), Project: project,
		Embed: embed, Model: model, Shell: "logos",
		Dir: repoHere(project), Vault: vaultPath(),
	})
	if err != nil {
		return err
	}
	ifEmpty := "No relevant memories."
	missing := false
	if project != "" {
		ifEmpty = fmt.Sprintf("No relevant memories in %s. Pass --all-projects to search every project.", project)
		if r.Empty() && !ops.ProjectExists(ix.DB, vaultPath(), project) {
			ifEmpty = fmt.Sprintf("No project named %s in this vault.", untrusted.Inline(project))
			missing = true
		}
	}
	if asJSON {
		// The one sentence that changes what an empty answer means: no
		// project by that name is not the same as a project with nothing on
		// the query.
		if missing {
			return printRecallJSON(query, r, ifEmpty)
		}
		return printRecallJSON(query, r)
	}
	fmt.Println(r.Text(ifEmpty))
	return nil
}
