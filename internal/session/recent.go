package session

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Coder8124/logos/internal/project"
	"github.com/Coder8124/logos/internal/untrusted"
)

// RecentProject is a project with at least one checkpoint, and the newest one.
type RecentProject struct {
	Name   string
	Latest Checkpoint
}

// RecentProjects lists the projects that have checkpoints, most recently
// worked on first.
//
// A worktree's checkpoints count for its project rather than making a row of
// their own: Conversations reads the worktree scopes too, so the project is
// the name that leads to all of them. A project holding only working notes is
// left out, because there is no stopping place in it to offer.
func RecentProjects(vaultDir string) ([]RecentProject, error) {
	scopes, err := Scopes(vaultDir)
	if err != nil {
		return nil, err
	}
	newest := map[string]Checkpoint{}
	for _, s := range scopes {
		c, err := Latest(vaultDir, s)
		if err != nil || c == nil {
			continue // one unreadable scope must not hide the others
		}
		name, _, _ := strings.Cut(s, "/")
		if have, ok := newest[name]; !ok || c.TS > have.TS {
			newest[name] = *c
		}
	}
	out := make([]RecentProject, 0, len(newest))
	for name, c := range newest {
		out = append(out, RecentProject{Name: name, Latest: c})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Latest.TS != out[j].Latest.TS {
			return out[i].Latest.TS > out[j].Latest.TS
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// ProjectLine is one row of the project picker: name, age, what was being
// done. Flattened and stripped for the reason ConversationLine is.
func ProjectLine(p RecentProject) string {
	task := untrusted.Inline(p.Latest.Task)
	if task == "" {
		task = "(no task recorded)"
	}
	return noControl(fmt.Sprintf("%s  %s  %s", untrusted.Inline(p.Name), project.Age(p.Latest.TS), task))
}
