package deadend

import (
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/Coder8124/logos/internal/provider"
)

// A cache, not a record: every row is the embedding of ruling text that lives
// in the vault's markdown, so deleting the index costs one slower check and
// nothing else. Keyed by the text rather than by checkpoint, because the same
// ruling reaches the corpus from a checkpoint and from the note it was folded
// out of, and an edit to the text is a different ruling that needs a new vector.
const vectorSchema = `CREATE TABLE IF NOT EXISTS ruling_vectors (
    fingerprint TEXT NOT NULL,
    model       TEXT NOT NULL,
    vec         BLOB NOT NULL,
    PRIMARY KEY (fingerprint, model)
)`

// The same cache for the entries recall and context search. Its own table
// because a ruling check prunes every vector outside its corpus, and would
// throw away each decision's and question's on its way past.
const entrySchema = `CREATE TABLE IF NOT EXISTS entry_vectors (
    fingerprint TEXT NOT NULL,
    model       TEXT NOT NULL,
    vec         BLOB NOT NULL,
    PRIMARY KEY (fingerprint, model)
)`

// vectorCache is one of those tables and what its rows are vectors of.
type vectorCache struct {
	table, schema string
	what          string // for the sentence saying how many are still to embed
	prune         bool   // whether a text missing from one call is gone for good
}

var (
	rulingCache = vectorCache{"ruling_vectors", vectorSchema, "rulings", true}
	// Not pruned: a search covers one project, and the vectors it does not
	// name are another project's rather than stale.
	entryCache = vectorCache{"entry_vectors", entrySchema, "entries", false}
)

// EntryVectors is rulingVectors for the texts of recorded entries.
func EntryVectors(db *sql.DB, p *provider.Provider, model string, texts []string) ([][]float32, error) {
	return entryCache.vectors(db, p, model, texts)
}

// embedBatch caps one embeddings request. A single request holding the whole
// corpus failed intermittently at 900 inputs with a reset connection.
const embedBatch = 256

// fillBudget bounds the embedding one check does for rulings the cache has no
// vector for. A runtime answering every batch in time still took 108 s to
// embed a cold 2,001-checkpoint vault before tried printed anything; a hook
// that shells out to it is killed long before that. Each batch is cached as it
// lands, so a check cut short leaves the next one less to do.
var fillBudget = 5 * time.Second

// rulingVectors returns one vector per text, embedding only the texts the cache
// has no vector for under this model. A text whose batch failed gets a nil
// vector, which scores 0, and the first such error is returned so the caller
// can say the semantic check did not cover everything.
func rulingVectors(db *sql.DB, p *provider.Provider, model string, texts []string) ([][]float32, error) {
	return rulingCache.vectors(db, p, model, texts)
}

func (c vectorCache) vectors(db *sql.DB, p *provider.Provider, model string, texts []string) ([][]float32, error) {
	vecs := make([][]float32, len(texts))
	cached := map[string][]float32{}
	useCache := db != nil
	if useCache {
		if _, err := db.Exec(c.schema); err != nil {
			useCache = false
		}
	}
	if useCache {
		if rows, err := db.Query(`SELECT fingerprint, vec FROM `+c.table+` WHERE model = ?`, model); err == nil {
			for rows.Next() {
				var fp string
				var blob []byte
				if rows.Scan(&fp, &blob) == nil {
					cached[fp] = blobToFloats(blob)
				}
			}
			rows.Close()
		}
	}

	current := map[string]bool{}
	pending := map[string][]int{} // fingerprint → every position holding that text
	var order []string
	for i, text := range texts {
		fp := fingerprint(text)
		current[fp] = true
		if v, ok := cached[fp]; ok {
			vecs[i] = v
			continue
		}
		if _, seen := pending[fp]; !seen {
			order = append(order, fp)
		}
		pending[fp] = append(pending[fp], i)
	}

	var firstErr error
	began, embedded := time.Now(), 0
	for start := 0; start < len(order); start += embedBatch {
		if start > 0 && time.Since(began) > fillBudget {
			// Joined, not dropped behind an earlier batch's error: what was
			// left unembedded is the part the reader needs the number for.
			firstErr = errors.Join(firstErr, fmt.Errorf("embedded %d of %d new %s in %s; the rest are embedded by the next checks",
				embedded, len(order), c.what, time.Since(began).Round(100*time.Millisecond)))
			break
		}
		chunk := order[start:min(start+embedBatch, len(order))]
		inputs := make([]string, len(chunk))
		for j, fp := range chunk {
			inputs[j] = texts[pending[fp][0]]
		}
		got, err := p.Embed(model, inputs)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		embedded += len(chunk)
		for j, fp := range chunk {
			for _, i := range pending[fp] {
				vecs[i] = got[j]
			}
		}
		if useCache {
			c.store(db, model, chunk, got)
		}
	}

	// Rulings are rarely removed, but a vector for text no longer in the corpus
	// is dead weight loaded on every call. Only pruned after a complete pass, so
	// a failed batch never discards vectors that are merely unreachable today.
	if c.prune && useCache && firstErr == nil {
		for fp := range cached {
			if !current[fp] {
				db.Exec(`DELETE FROM `+c.table+` WHERE fingerprint = ? AND model = ?`, fp, model)
			}
		}
	}
	return vecs, firstErr
}

// store writes one batch in a transaction. A failed write is not an
// error for the check: the vectors were used, and the next call embeds again.
func (c vectorCache) store(db *sql.DB, model string, fps []string, vecs [][]float32) {
	tx, err := db.Begin()
	if err != nil {
		return
	}
	for j, fp := range fps {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO `+c.table+` (fingerprint, model, vec) VALUES (?, ?, ?)`,
			fp, model, floatsToBlob(vecs[j])); err != nil {
			tx.Rollback()
			return
		}
	}
	tx.Commit()
}

func fingerprint(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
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
