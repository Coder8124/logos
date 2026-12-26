package main

import (
	"fmt"
	"os"
	"slices"

	"github.com/Coder8124/logos/internal/scope"
	"github.com/Coder8124/logos/internal/session"
)

// otherProjects is every project with a checkpoint except here, most recently
// worked on first. here is compared as the vault files it, and by the folder
// its history is really in, so a project is never offered as an alternative to
// itself under another spelling.
func otherProjects(vaultDir, here string) ([]session.RecentProject, error) {
	recent, err := session.RecentProjects(vaultDir)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(recent, func(p session.RecentProject) bool {
		return p.Name == session.SafeScope(here) || p.Name == session.HistoryScope(vaultDir, here)
	}), nil
}

// chooseResumeProject asks which project a bare `logos resume` meant, for a
// person standing in a folder no agent has checkpointed from: the wrong
// directory is the usual reason, and "nothing recorded" left them to retype
// the command with a name. This folder's project stays first and preselected,
// so Enter still does what the command did — its notes and memories are there
// even when no checkpoint is. ok=false is a cancel.
func chooseResumeProject(here string, others []session.RecentProject) (chosen *session.RecentProject, ok bool, err error) {
	rows := []string{here + " — where you are now, no checkpoint yet"}
	for _, p := range others {
		rows = append(rows, session.ProjectLine(p))
	}
	i, res, _, err := pickOnTerminal(menu{
		title: "Resume which project?", hint: "↑/↓ to move, Enter to choose, q to cancel", rows: rows,
	})
	switch {
	case err != nil:
		return nil, false, err
	case res != picked:
		return nil, false, nil
	case i == 0:
		return nil, true, nil
	}
	return &others[i-1], true, nil
}

// projectFolder is the folder a project's last checkpoint was made in, and ""
// when none was recorded, it is not on this machine any more, or it is another
// project's: a project that is one part of a repository records the whole
// repository's folder, whose CLAUDE.md and history are not that part's.
func projectFolder(p session.RecentProject) string {
	root := p.Latest.Git.Root
	if info, err := os.Stat(root); root == "" || err != nil || !info.IsDir() {
		return ""
	}
	if session.SafeScope(scope.Name(root)) != p.Name {
		return ""
	}
	return root
}

// importTarget is the answer to "import for which project?". The zero value is
// "as each source does without being told".
type importTarget struct {
	project string
	// elsewhere says the project is not the one the user is standing in, so
	// what this folder holds is not its. dir is its own folder, "" if unknown.
	elsewhere bool
	dir       string
}

// readsAFolder are the sources that read a project's folder rather than a
// store covering every project.
var readsAFolder = append([]string{"git"}, folderSources...)

// chooseImportProject asks which project the ticked sources are imported for.
// The folder the user is in is first and preselected; the rest are for an
// import run from somewhere else. It does not ask when there is only one
// possible answer, or when every source came with a folder of its own.
func chooseImportProject(chosen []importSource) (importTarget, bool, error) {
	asked, everywhere := false, false
	for _, s := range chosen {
		if s.dir == "" {
			asked = true
			everywhere = everywhere || !slices.Contains(readsAFolder, s.from)
		}
	}
	if !asked {
		return importTarget{}, true, nil
	}
	var rows []string
	var targets []importTarget
	add := func(row string, t importTarget) { rows, targets = append(rows, row), append(targets, t) }

	here := projectHere()
	if here != "" {
		add(here+" — where you are now", importTarget{project: here})
	}
	if everywhere {
		add("every project — all that these sources hold", importTarget{})
	}
	others, err := otherProjects(vaultPath(), here)
	if err != nil {
		// Only the shortcuts are lost; the question still has its answers.
		fmt.Fprintf(os.Stderr, "logos: could not list your other projects (%v)\n", err)
	}
	for _, p := range others {
		t := importTarget{project: p.Name, elsewhere: true, dir: projectFolder(p)}
		// The vault keeps a flattened name; the folder gives the one an agent
		// working in it uses.
		if t.dir != "" {
			t.project = scope.Name(t.dir)
		}
		add(session.ProjectLine(p), t)
	}
	if len(rows) < 2 {
		return importTarget{}, true, nil
	}
	i, res, _, err := pickOnTerminal(menu{
		title: "Import for which project?", hint: "Enter or click to choose, q cancels", rows: rows, mouse: true,
	})
	if err != nil || res != picked {
		return importTarget{}, false, err
	}
	return targets[i], true, nil
}

// args is the command line that imports source s for the target. For a project
// that is not here, a source that reads a folder must be given that project's
// own: with --project alone it would file this folder's CLAUDE.md or history
// under the other project's name.
func (t importTarget) args(s importSource, args []string) ([]string, error) {
	if t.project == "" {
		return args, nil
	}
	out := append(dropFlag(args, "--project"), "--project", t.project)
	if !t.elsewhere || !slices.Contains(readsAFolder, s.from) {
		return out, nil
	}
	if t.dir == "" {
		return nil, fmt.Errorf("skipped: no folder on this machine is known to be %s's; name it with --dir", t.project)
	}
	return append(out, "--dir", t.dir), nil
}
