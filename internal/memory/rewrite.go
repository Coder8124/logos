package memory

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Coder8124/logos/internal/vault"
)

// RewriteFiles applies edit to every line of each kind's digest and of every
// memory's own file, and returns how many memories changed. A memory is on two
// lines, its file's and the digest's, and is counted once.
//
// It lives here and not in the caller because of the stamps. `logos project
// rename` used to rewrite the digest itself, so the bytes on disk no longer
// matched the stamp and every later write of that kind was refused as a hand
// edit nobody had made. It also never looked inside memories/<kind>/, the
// files an index reads, so the next `logos index` put the old project back.
//
// A file a person really did edit keeps its old stamp: the edit is still there
// for `logos index` to adopt, and a write must still refuse to go over it.
//
// dryRun counts and writes nothing, lock files included.
func RewriteFiles(db *sql.DB, dir string, dryRun bool, edit func(line string) (string, bool)) (int, error) {
	total := 0
	for _, kind := range kinds {
		n, err := rewriteKind(db, dir, kind, dryRun, edit)
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func rewriteKind(db *sql.DB, dir string, kind Kind, dryRun bool, edit func(string) (string, bool)) (int, error) {
	if !dryRun {
		g, err := vault.Lock(dir, "memory-"+string(kind))
		if err != nil {
			return 0, err
		}
		defer g.Unlock()
	}

	count := 0
	filed := map[string]bool{}
	kindDir := filepath.Join(dir, Dir, string(kind))
	entries, err := os.ReadDir(kindDir)
	if err != nil && !os.IsNotExist(err) {
		return 0, err
	}
	for _, en := range entries {
		// A sync client's conflict copy is never read as a memory (see
		// readKindFiles), so it is not one to rename either.
		if en.IsDir() || !strings.HasSuffix(en.Name(), ".md") || vault.ConflictOriginal(en.Name()) != "" {
			continue
		}
		uid := strings.TrimSuffix(en.Name(), ".md")
		filed[uid] = true
		changed, err := rewriteFile(filepath.Join(kindDir, en.Name()), dryRun, edit, fileClaim(db, uid))
		if err != nil {
			return count, fmt.Errorf("memories/%s/%s: %w", kind, en.Name(), err)
		}
		if len(changed) > 0 {
			count++
		}
	}

	changed, err := rewriteFile(filepath.Join(dir, Dir, string(kind)+".md"), dryRun, edit, digestClaim(db, kind))
	if err != nil {
		if os.IsNotExist(err) {
			return count, nil
		}
		return count, fmt.Errorf("memories/%s.md: %w", kind, err)
	}
	// A digest line with no file of its own is a memory from before each had
	// one. The rest were counted above.
	for _, line := range changed {
		if m := parseKind(kind, line); len(m) == 0 || !filed[m[0].Uid] {
			count++
		}
	}
	return count, nil
}

// claim is how one file's stamp is checked and moved along with its bytes.
type claim struct {
	mine    func(sum [sha256.Size]byte) bool
	pending func(sum [sha256.Size]byte)
	settle  func(sum [sha256.Size]byte)
}

func fileClaim(db *sql.DB, uid string) claim {
	return claim{
		mine: func(sum [sha256.Size]byte) bool {
			if db == nil {
				return false
			}
			last, stamped := fileStampSeen(db, uid)
			next, nextStamped := fileStampSeen(db, pendingUID(uid))
			mine, _ := ours(sum, last, stamped, next, nextStamped)
			return mine
		},
		pending: func(sum [sha256.Size]byte) { fileStamp(db, pendingUID(uid), sum) },
		settle:  func(sum [sha256.Size]byte) { settleFileStamp(db, uid, sum) },
	}
}

func digestClaim(db *sql.DB, kind Kind) claim {
	return claim{
		mine: func(sum [sha256.Size]byte) bool {
			if db == nil {
				return false
			}
			last, stamped := stampSeen(db, kind)
			next, nextStamped := stampSeen(db, pendingKind(kind))
			mine, _ := ours(sum, last, stamped, next, nextStamped)
			return mine
		},
		pending: func(sum [sha256.Size]byte) { stamp(db, pendingKind(kind), sum) },
		settle:  func(sum [sha256.Size]byte) { settleStamp(db, kind, sum) },
	}
}

// rewriteFile edits one file's lines and returns the changed ones as they now
// read. The stamp is claimed before the write and settled after it, as every
// other write here does, so a kill between the two is not read as a hand edit.
func rewriteFile(path string, dryRun bool, edit func(string) (string, bool), c claim) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(raw), "\n")
	var changed []string
	for i, line := range lines {
		if out, ok := edit(line); ok {
			lines[i] = out
			changed = append(changed, out)
		}
	}
	if len(changed) == 0 || dryRun {
		return changed, nil
	}
	mine := c.mine(sha256.Sum256(raw))
	out := []byte(strings.Join(lines, "\n"))
	sum := sha256.Sum256(out)
	if mine {
		c.pending(sum)
	}
	if err := vault.WriteAtomic(path, out); err != nil {
		return nil, err
	}
	if mine {
		c.settle(sum)
	}
	return changed, nil
}
