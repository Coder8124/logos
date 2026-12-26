package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/Coder8124/logos/internal/memory"
	"github.com/Coder8124/logos/internal/scope"
	"github.com/Coder8124/logos/internal/vault"
	"gopkg.in/yaml.v3"
)

// Basic Memory is the other markdown-on-disk memory for agents. Its format is
// documented (docs/NOTE-FORMAT.md in its repository), so notes go both ways: an
// observation, `- [category] text`, is what a Logos memory is.
const basicMemorySource = "basic-memory"

// basicMemoryFront is what is read from a note, and what an export writes.
// Basic Memory keeps keys it does not know, so the logos_ ones survive it.
type basicMemoryFront struct {
	Title string `yaml:"title,omitempty"`
	Type  string `yaml:"type,omitempty"`
	// Export marks a note this program wrote. Its observations are memories
	// word for word, so importing one back must not reword them: a changed
	// text is a new memory, and one the user forgot would return as another.
	Export  int    `yaml:"logos_export,omitempty"`
	Project string `yaml:"logos_project,omitempty"`
}

func basicMemoryDir(args []string) (string, error) {
	dir := flagStr(args, "--dir", "")
	if dir == "" {
		if hasFlag(args, "--dir") {
			return "", errors.New("--dir needs a folder")
		}
		dir = "~/" + basicMemorySource
	}
	return filepath.Abs(expandHome(dir))
}

func runImportBasicMemory(args []string) error {
	dir, err := basicMemoryDir(args)
	if err != nil {
		return err
	}
	info, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("no Basic Memory folder at %s; name yours with --dir", dir)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is a file; --dir takes the folder the notes are in", dir)
	}
	files, bare, err := readBasicMemory(dir, scope.NormalizeArg(flagStr(args, "--project", "")))
	if err != nil {
		return err
	}
	if bare > 0 {
		fmt.Printf("Left out %d %s with no observations (`- [category] text`): prose is not split into memories.\n", bare, plural(bare, "note"))
	}
	return queueRuleFiles(basicMemorySource, dir, files, args)
}

// readBasicMemory reads the observations of every note under dir, and counts
// the notes that had none. A note's own folder says nothing about which
// repository it is for, so without a project its observations are for every
// one, and the preview says so.
func readBasicMemory(dir, project string) (files []ruleFile, bare int, err error) {
	paths, err := filesUnder(dir, ".md")
	if err != nil {
		return nil, 0, err
	}
	for _, p := range paths {
		// .obsidian, .trash and .git hold copies and configuration.
		if rel, err := filepath.Rel(dir, p); err == nil && strings.Contains("/"+filepath.ToSlash(rel), "/.") {
			continue
		}
		shown := redactHome(p)
		raw, err := os.ReadFile(p)
		if err != nil {
			files = append(files, ruleFile{shown: shown, skip: "could not be read: " + err.Error()})
			continue
		}
		head, body := splitFrontmatter(string(raw))
		var front basicMemoryFront
		if err := yaml.Unmarshal([]byte(head), &front); err != nil {
			files = append(files, ruleFile{shown: shown, skip: "its frontmatter could not be read: " + err.Error()})
			continue
		}
		title := strings.Join(strings.Fields(front.Title), " ")
		if title == "" {
			title = strings.TrimSuffix(filepath.Base(p), ".md")
		}
		in := project
		if front.Export > 0 {
			title = ""
			if in == "" {
				in = front.Project
			}
		}
		// A ruleFile has one kind, so a note is one per kind it holds; the
		// preview adds them up by folder.
		byKind := map[memory.Kind]int{}
		for _, o := range observations(body, front.Export > 0) {
			text := o.text
			// The title carries the subject: "timeout is 30s" is recalled
			// far from the note that said what times out.
			if title != "" && !strings.Contains(strings.ToLower(text), strings.ToLower(title)) {
				text = title + ": " + text
			}
			i, ok := byKind[o.kind]
			if !ok {
				i = len(files)
				byKind[o.kind] = i
				files = append(files, ruleFile{shown: shown, project: in, kind: o.kind})
			}
			files[i].items = append(files[i].items, text)
		}
		if len(byKind) == 0 {
			bare++
		}
	}
	return files, bare, nil
}

type observation struct {
	kind memory.Kind
	text string
}

var (
	bmObservation = regexp.MustCompile(`^\[([^\[\]()]+)\]\s+(\S.*)$`)
	// A #tag starts with a letter here, so "see #412" is not one.
	bmTag          = regexp.MustCompile(`(?:^|\s)#\pL[^\s#]*`)
	bmTrailingTags = regexp.MustCompile(`(?:\s+#\pL[^\s#]*)+$`)
	bmCheckbox     = regexp.MustCompile(`^\[[ xX-]\](\s|$)`)
	bmLink         = regexp.MustCompile(`^\[[^\]]*\]\(`)
)

// observations are the list items Basic Memory itself would index as
// observations. Relations, checkboxes and links are list items too, and are
// not. exact is for a note Logos wrote, whose text is taken as it stands.
func observations(body string, exact bool) []observation {
	var out []observation
	for _, item := range listItems(body, exact) {
		if bmCheckbox.MatchString(item) || bmLink.MatchString(item) {
			continue
		}
		category, text := "note", item
		if m := bmObservation.FindStringSubmatch(item); m != nil {
			category, text = strings.ToLower(strings.TrimSpace(m[1])), m[2]
		} else if exact || strings.Contains(item, "[[") || !bmTag.MatchString(item) {
			continue
		}
		if !exact {
			text = strings.TrimSpace(bmTrailingTags.ReplaceAllString(text, ""))
		}
		if text == "" {
			continue
		}
		kind := memory.Kind(category)
		switch kind {
		case memory.Preference, memory.Person, memory.Fact, memory.Context, memory.Procedure:
		default:
			kind = memory.Fact
		}
		out = append(out, observation{kind, text})
	}
	return out
}

// listItems is the first paragraph of each list item, nested ones included,
// outside code blocks and comments. exact items are one line each, unaltered.
func listItems(body string, exact bool) []string {
	var out, cur []string
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.Join(strings.Fields(strings.Join(cur, " ")), " "))
		}
		cur = nil
	}
	fence, comment := "", false
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		if exact {
			if rest, ok := strings.CutPrefix(t, "- "); ok {
				out = append(out, rest)
			}
			continue
		}
		if fence != "" {
			if strings.HasPrefix(t, fence) {
				fence = ""
			}
			continue
		}
		line, comment = uncommented(line, comment)
		t = strings.TrimSpace(line)
		switch m := ruleListItem.FindStringSubmatch(t); {
		case strings.HasPrefix(t, "```"), strings.HasPrefix(t, "~~~"):
			flush()
			fence = t[:3]
		case m != nil:
			flush()
			cur = []string{m[1]}
		case t == "", ruleHeading.MatchString(t):
			flush()
		case cur != nil:
			cur = append(cur, t)
		}
	}
	flush()
	return out
}

// runExport writes memories out as Basic Memory notes: what Logos learned is
// the user's to take elsewhere, in a format another tool reads.
func runExport(args []string) error {
	if to := flagStr(args, "--to", ""); to != basicMemorySource {
		return errors.New("usage: logos export --to basic-memory [--dir DIR] [--project P] [--dry-run] [--force]")
	}
	only := scope.NormalizeArg(flagStr(args, "--project", ""))
	if only == "" && hasFlag(args, "--project") {
		return errors.New("--project needs a name")
	}
	dir, err := basicMemoryDir(args)
	if err != nil {
		return err
	}
	// Only a folder the user named is created. Making ~/basic-memory for
	// someone who keeps theirs elsewhere would export to where nothing reads.
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) && !hasFlag(args, "--dir") {
		return fmt.Errorf("no Basic Memory folder at %s; name where the notes should go with --dir", dir)
	}
	if insideDir(vaultPath(), dir) {
		return fmt.Errorf("%s is inside the Logos vault, which would index the export as notes of its own; choose another --dir", dir)
	}

	ix, err := openIndexQuiet()
	if err != nil {
		return err
	}
	defer ix.Close()
	if err := memory.Init(ix.DB); err != nil {
		return err
	}
	// A deleted index reads as no memories, and the export would be empty.
	synced, err := ix.Synced()
	if err != nil {
		return err
	}
	if !synced {
		if err := indexPass(ix, os.Stderr, nil, ""); err != nil {
			return fmt.Errorf("the index had to be rebuilt to read your memories, and the rebuild failed, so nothing was exported: %w", err)
		}
		fmt.Println("The index was missing, so it was rebuilt from the vault first.")
	}
	all, err := memory.All(ix.DB)
	if err != nil {
		return err
	}
	pending, err := memory.Pending(ix.DB)
	if err != nil {
		return err
	}

	byProject := map[string][]memory.Memory{"": nil}
	excluded, theirs, waiting := 0, 0, 0
	for _, m := range all {
		// Every project keeps its place even when its memories are left out,
		// so a note's file name does not depend on --project.
		if _, ok := byProject[m.Project]; !ok {
			byProject[m.Project] = nil
		}
		switch {
		case only != "" && m.Project != only:
		case m.Pin == memory.PinNever:
			excluded++
		case m.Source == basicMemorySource:
			theirs++
		default:
			byProject[m.Project] = append(byProject[m.Project], m)
		}
	}
	for _, m := range pending {
		if only == "" || m.Project == only {
			waiting++
		}
	}
	// A mistyped name would otherwise export nothing and call it a success.
	if _, ok := byProject[only]; !ok && waiting == 0 {
		var known []string
		for p := range byProject {
			if p != "" {
				known = append(known, p)
			}
		}
		slices.Sort(known)
		return fmt.Errorf("no memories for project %q, so nothing was exported; projects with memories: %s", only, strings.Join(known, ", "))
	}
	projects := make([]string, 0, len(byProject))
	for p := range byProject {
		projects = append(projects, p)
	}
	slices.Sort(projects)
	names := noteNames(projects)

	dry := hasFlag(args, "--dry-run")
	out := filepath.Join(dir, "logos")
	written, notes, same := 0, 0, 0
	var kept []string
	for _, p := range projects {
		ms := byProject[p]
		if len(ms) == 0 {
			continue
		}
		note, err := basicMemoryNote(p, ms)
		if err != nil {
			return err
		}
		path := filepath.Join(out, names[p]+".md")
		old, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		exists := err == nil
		if exists && bytes.Equal(old, note) {
			same++
			continue
		}
		// Basic Memory and its agents edit notes in place, so a note that
		// differs may hold something written since, and only there.
		if exists && !hasFlag(args, "--force") {
			kept = append(kept, redactHome(path))
			continue
		}
		if !dry {
			if err := os.MkdirAll(out, 0o755); err != nil {
				return fmt.Errorf("exported %d memories in %d notes, then: %w", written, notes, err)
			}
			if err := vault.WriteAtomic(path, note); err != nil {
				return fmt.Errorf("exported %d memories in %d notes, then writing %s failed: %w", written, notes, path, err)
			}
		}
		notes++
		written += len(ms)
		verb := "wrote"
		if dry {
			verb = "would write"
		}
		if exists {
			verb += " over"
		}
		fmt.Printf("  %s %s — %d %s\n", verb, redactHome(path), len(ms), plural2(len(ms), "memory", "memories"))
	}

	if dry {
		fmt.Printf("%d %s would be exported in %d %s. Nothing was written.\n", written, plural2(written, "memory", "memories"), notes, plural(notes, "note"))
	} else {
		fmt.Printf("Exported %d %s in %d %s to %s.\n", written, plural2(written, "memory", "memories"), notes, plural(notes, "note"), redactHome(out))
	}
	if same > 0 {
		fmt.Printf("%d %s already up to date.\n", same, plural2(same, "note was", "notes were"))
	}
	if waiting > 0 {
		fmt.Printf("Left out %d still waiting in `logos review`.\n", waiting)
	}
	if excluded > 0 {
		fmt.Printf("Left out %d you excluded from recall.\n", excluded)
	}
	if theirs > 0 {
		fmt.Printf("Left out %d that came from Basic Memory in the first place.\n", theirs)
	}
	if len(kept) > 0 {
		// An error, not a line among the counts: a script that exports nightly
		// has to learn that its notes stopped changing.
		return fmt.Errorf("%d %s there already and differ, so they were not touched (--force replaces them): %s",
			len(kept), plural2(len(kept), "note is", "notes are"), strings.Join(kept, ", "))
	}
	return nil
}

// insideDir says whether path is dir or below it, links resolved. The part of
// path that does not exist yet is judged by its nearest folder that does.
func insideDir(dir, path string) bool {
	resolved := func(p string) string {
		rest := ""
		for {
			if r, err := filepath.EvalSymlinks(p); err == nil {
				return filepath.Join(r, rest)
			}
			parent := filepath.Dir(p)
			if parent == p {
				return filepath.Join(p, rest)
			}
			rest = filepath.Join(filepath.Base(p), rest)
			p = parent
		}
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	rel, err := filepath.Rel(resolved(dir), resolved(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

var notInNoteName = regexp.MustCompile(`[^\pL\pN._-]+`)

// noteNames gives each project a file name of its own. A project can be called
// anything, "../x" included, and two that differ only in case or in a slash
// would otherwise be one file, the second written over the first.
func noteNames(projects []string) map[string]string {
	names, taken := map[string]string{}, map[string]bool{}
	for _, p := range projects {
		base := strings.Trim(notInNoteName.ReplaceAllString(p, "-"), ".-")
		if p == "" {
			base = "every-project"
		} else if base == "" {
			base = "project"
		}
		name := base
		for n := 2; taken[strings.ToLower(name)]; n++ {
			name = fmt.Sprintf("%s-%d", base, n)
		}
		taken[strings.ToLower(name)] = true
		names[p] = name
	}
	return names
}

// basicMemoryNote is one project's memories as a note, the same bytes for the
// same memories: no date of export in it, so an unchanged one is recognised.
func basicMemoryNote(project string, ms []memory.Memory) ([]byte, error) {
	title := "Logos memory: " + project
	if project == "" {
		title = "Logos memory: every project"
	}
	head, err := yaml.Marshal(basicMemoryFront{Title: title, Type: "note", Export: 1, Project: project})
	if err != nil {
		return nil, err
	}
	// Salience fades daily, so the order All gives changes by itself.
	ms = slices.Clone(ms)
	slices.SortFunc(ms, func(a, b memory.Memory) int {
		if c := strings.Compare(string(a.Kind), string(b.Kind)); c != 0 {
			return c
		}
		return strings.Compare(a.Text, b.Text)
	})
	var b bytes.Buffer
	fmt.Fprintf(&b, "---\n%s---\n\n# %s\n\n## Observations\n\n", head, title)
	for _, m := range ms {
		text := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(m.Text)
		fmt.Fprintf(&b, "- [%s] %s\n", m.Kind, strings.TrimSpace(text))
	}
	return b.Bytes(), nil
}
