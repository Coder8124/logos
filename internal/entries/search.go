package entries

import (
	"database/sql"
	"math"
	"sort"
	"strings"
	"unicode"

	"github.com/Coder8124/logos/internal/deadend"
	"github.com/Coder8124/logos/internal/provider"
	"github.com/Coder8124/logos/internal/text"
	"github.com/Coder8124/logos/internal/textmatch"
)

// asking are the words of a question that say nothing about its subject and
// textmatch.Stopwords leaves in, because its callers skip short words anyway.
// Search cannot skip them: "lr", "kv" and "ci" are the whole subject of some
// questions. Left in, they count as asked-about words no entry has, and every
// question reads as half unanswered.
var asking = map[string]bool{
	"a": true, "an": true, "i": true, "s": true, "t": true, "is": true, "it": true, "be": true, "am": true,
	"to": true, "of": true, "in": true, "on": true, "at": true, "as": true, "by": true, "or": true, "if": true,
	"so": true, "up": true, "do": true, "we": true, "us": true, "me": true, "my": true, "no": true, "any": true,
	"you": true, "your": true, "how": true, "why": true, "who": true, "can": true, "had": true, "may": true,
	"re": true, "don": true, "doesn": true, "didn": true, "isn": true, "aren": true, "ve": true, "ll": true,
	"there": true, "these": true, "those": true, "them": true, "ever": true, "yet": true, "already": true,
	"still": true, "get": true, "got": true, "gets": true, "one": true, "ones": true, "thing": true, "things": true,
	"happen": true, "happens": true, "happened": true, "decide": true, "decided": true, "called": true,
}

// words splits text for searching. A name written as code is split where its
// capitals are, so "review queue" finds ReviewQueue.
func words(s string) []string {
	var b strings.Builder
	var prev rune
	for _, r := range s {
		if unicode.IsUpper(r) && (unicode.IsLower(prev) || unicode.IsDigit(prev)) {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
		prev = r
	}
	return textmatch.Words(b.String())
}

// queryWords are the distinct words of a question worth looking for. A
// question made of nothing else keeps them all, rather than matching nothing.
func queryWords(q string) []string {
	all := words(q)
	var out []string
	seen := map[string]bool{}
	for _, w := range all {
		if !seen[w] && !textmatch.Stopwords[w] && !asking[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}

// BM25's usual constants: how fast a repeated word stops counting, and how
// much a long entry is discounted for having more words to match with.
const (
	k1 = 1.2
	b  = 0.75
)

// CoverageFloor is how much of a question an entry has to be about before it
// is an answer rather than the nearest thing on file. Words are weighed by how
// rare they are here, so sharing "memory" in a project about memory is worth
// little, and a word the project never used weighs the most: a question
// about refunds in a project with none is not answered by whatever says
// "customer".
const CoverageFloor = 0.4

// alongside is the lower bar for the entries listed after one that cleared
// CoverageFloor. Once something recorded is about the question, the entry that
// settles it is often worded differently from it and scores just below: with
// one bar for all, the near miss is dropped and only its neighbour is shown.
const alongside = 0.25

// scored is an entry with how well it matched.
type scored struct {
	i        int
	score    float64
	coverage float64
	matched  int
}

// Shown is how many entries a search returns when its caller does not say.
const Shown = 5

const (
	// sameMeaning is how alike a question and an entry must be, as a local
	// model reads them, for the entry to be added without the words matching.
	// On a 1,581-entry project the nearest entry to any of ten questions with
	// no recorded answer scored 0.64.
	sameMeaning = 0.68
	// addedByModel caps those: they go under the keyword matches, and are
	// there for the question worded unlike its answer, not to double the list.
	addedByModel = 2
	// embedCap is how much of an entry the model reads. Its point is in its
	// first lines, and an over-long input fails the whole batch it is in.
	embedCap = 1500
)

// Find is Search, and with a local model also the entries that mean what was
// asked without sharing its words. The model only ever adds: a machine with
// none gets the same keyword matches in the same order. The error says the
// model could not look at everything; the entries returned beside it stand.
func Find(db *sql.DB, p *provider.Provider, model string, es []Entry, question string, k int) ([]Entry, error) {
	if k <= 0 {
		k = Shown
	}
	hits := Search(es, question, k)
	if p == nil || len(es) == 0 || len(queryWords(question)) == 0 {
		return hits, nil
	}
	asked, err := p.Embed(model, []string{question})
	if err != nil {
		return hits, err
	}
	if len(asked) == 0 {
		return hits, nil
	}
	texts := make([]string, len(es))
	for i, e := range es {
		texts[i] = text.Ellipsize(e.Text, embedCap)
	}
	vecs, err := deadend.EntryVectors(db, p, model, texts)
	have := map[string]bool{}
	for _, h := range hits {
		have[h.key()] = true
	}
	var near []scored
	for i := range es {
		if sim, ok := deadend.Similarity(asked[0], vecs[i]); ok && sim >= sameMeaning && !have[es[i].key()] {
			near = append(near, scored{i: i, score: sim})
		}
	}
	sort.SliceStable(near, func(a, b int) bool { return near[a].score > near[b].score })
	for _, n := range near[:min(addedByModel, len(near))] {
		// On top of the usual number, never of a smaller one asked for.
		if k < Shown && len(hits) >= k {
			break
		}
		hits = append(hits, es[n.i])
	}
	return hits, err
}

// key tells one entry from another across a search's two halves.
func (e Entry) key() string {
	return string(e.Kind) + "\x00" + e.Project + "\x00" + e.Source + "\x00" + e.Text
}

// Search returns the entries that answer the question, best first, at most k.
// Empty means nothing recorded is about it, which is an answer: a caller that
// is handed the nearest miss instead believes it.
func Search(es []Entry, question string, k int) []Entry {
	qs := queryWords(question)
	ranked := rank(es, qs)
	need := min(2, len(qs)) // one shared word is a coincidence unless one is all that was asked
	answered := false
	for _, s := range ranked {
		if answered = s.matched >= need && s.coverage >= CoverageFloor; answered {
			break
		}
	}
	if !answered {
		return nil
	}
	var out []Entry
	for _, s := range ranked {
		if s.matched < need || s.coverage < alongside {
			continue
		}
		out = append(out, es[s.i])
	}
	// What was replaced or closed still answers "did we ever", marked as such,
	// but never ahead of something that stands, nor in its place: cut to k only
	// after the sort, or k retired entries would push out the one that holds.
	sort.SliceStable(out, func(a, b int) bool { return !out[a].Retired() && out[b].Retired() })
	if k > 0 && len(out) > k {
		out = out[:k]
	}
	return out
}

// rank scores every entry that shares a word with the question, best first.
func rank(es []Entry, qs []string) []scored {
	if len(es) == 0 || len(qs) == 0 {
		return nil
	}
	// By stem bucket, so a question's word is compared with the few that could
	// be the same word in another ending instead of with the whole vocabulary.
	want := map[string][]int{}
	for i, q := range qs {
		want[textmatch.AkinStem(q)] = append(want[textmatch.AkinStem(q)], i)
	}
	tf := make([][]float64, len(es)) // per entry, how often each question word is in it
	length := make([]float64, len(es))
	df := make([]float64, len(qs))
	total := 0.0
	for i, e := range es {
		ws := words(e.search)
		length[i] = float64(len(ws))
		total += length[i]
		for _, w := range ws {
			for _, q := range want[textmatch.AkinStem(w)] {
				if !textmatch.Akin(qs[q], w) {
					continue
				}
				if tf[i] == nil {
					tf[i] = make([]float64, len(qs))
				}
				if tf[i][q] == 0 {
					df[q]++
				}
				tf[i][q]++
			}
		}
	}
	n, avg := float64(len(es)), total/float64(len(es))
	idf := make([]float64, len(qs))
	asked := 0.0
	for q := range qs {
		idf[q] = math.Log(1 + (n-df[q]+0.5)/(df[q]+0.5))
		asked += idf[q]
	}
	var out []scored
	for i := range es {
		if tf[i] == nil {
			continue
		}
		s := scored{i: i}
		for q, f := range tf[i] {
			if f == 0 {
				continue
			}
			s.score += idf[q] * f * (k1 + 1) / (f + k1*(1-b+b*length[i]/avg))
			s.coverage += idf[q] / asked
			s.matched++
		}
		out = append(out, s)
	}
	// Stable over entries sorted newest first, so of two that match equally
	// the newer leads.
	sort.SliceStable(out, func(a, b int) bool { return out[a].score > out[b].score })
	return out
}
