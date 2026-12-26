package memory

import (
	"math"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Coder8124/logos/internal/textmatch"
)

// Hybrid retrieval for memory: BM25 lexical fused with vector similarity by
// reciprocal rank fusion, the same idea the vault index uses.
//
// Pure vector recall blurs on the exact tokens that identify a specific
// memory — a name, a place, an error code, the one word the question shares
// with the session that answers it. Lexical matching catches those; fusion
// keeps the conceptual reach of embeddings. On LongMemEval this is aimed
// squarely at the single-session-user case, where the answer is one buried
// concrete statement.

// Candidate is one thing being ranked — a stored memory or a benchmark session.
type Candidate struct {
	ID   string
	Text string
	Vec  []float32
}

// rrfK is how slowly a rank's reward falls off. The usual 60 is meant for lists
// thousands long; over the few dozen candidates ranked here it scores first and
// tenth place within 15% of each other, so a candidate middling in both arms
// beat one that was first in either.
const rrfK = 5.0

// Fuse returns a reciprocal-rank-fusion score per candidate (aligned to cands),
// combining vector similarity and BM25 lexical rankings, normalised to 0..1 by
// the top score so callers can blend it with other signals like salience.
//
// The words are ranked twice, each at half weight: over the whole text, and by
// the best single passage in it. A long text about many things buries the one
// passage that answers the query under the length of the rest. For a text of
// one passage the two agree, and the words weigh the same as the vector.
func Fuse(query string, qVec []float32, cands []Candidate) []float64 {
	if len(cands) == 0 {
		return nil
	}
	type sc struct {
		i   int
		val float64
	}

	// Only a candidate with a vector takes part in the vector arm. A missing
	// vector would score cosine 0 and still collect a rank reward, so a
	// vectorless memory — or every memory, when the query itself could not be
	// embedded — would be ranked by the arbitrary order of equal zeros. A
	// vector of another length came from a model the user has since switched
	// away from, and is missing in the same way.
	var vec []sc
	if len(qVec) > 0 {
		for i, c := range cands {
			if len(c.Vec) == len(qVec) {
				vec = append(vec, sc{i, cosine(qVec, c.Vec)})
			}
		}
	}
	docs := make([]string, len(cands))
	for i, c := range cands {
		docs[i] = c.Text
	}

	fused := make([]float64, len(cands))
	// Candidates that score the same share a rank. Ranked by position instead,
	// two memories that answer equally well were a whole place apart for being
	// stored in that order, and at this rrfK a place outweighs salience.
	reward := func(arm []sc, weight float64) {
		sort.Slice(arm, func(a, b int) bool { return arm[a].val > arm[b].val })
		rank := 0
		for i, s := range arm {
			if s.val != arm[rank].val {
				rank = i
			}
			fused[s.i] += weight / (rrfK + float64(rank))
		}
	}
	reward(vec, 1)
	for _, scores := range [][]float64{bm25(query, docs), bestPassage(query, docs)} {
		var lex []sc
		for i, v := range scores {
			// Only reward lexical rank when the doc actually matched a query term,
			// so a zero-overlap document does not ride its arbitrary bm25 ordering.
			if v > 0 {
				lex = append(lex, sc{i, v})
			}
		}
		reward(lex, 0.5)
	}

	var mx float64
	for _, f := range fused {
		if f > mx {
			mx = f
		}
	}
	if mx > 0 {
		for i := range fused {
			fused[i] /= mx
		}
	}
	return fused
}

// Relevance floor for recall. Fuse ranks, and a rank says nothing about
// whether anything matched: the top candidate always scores 1.0, so every query
// returned up to its limit and reinforced all of it (#44). Measured with
// nomic-embed-text on ten short memories and ten queries: unrelated pairs sit
// at a median cosine of 0.36 with a maximum of 0.48, a clear answer at
// 0.73-0.87, and the one vague query ("which package manager") put its answer
// at 0.48 — level with the noise. So no absolute threshold separates them
// alone. MinCosine drops what no query should reach (nonsense tops out at
// 0.39); CosineGap drops the band of noise behind a strong answer, and leaves a
// vague query's flat field whole rather than guess at it. The nomic
// search_query/search_document prefixes were measured too and widened the
// overlap, so they are not sent.
const (
	MinCosine = 0.45
	CosineGap = 0.15
)

// Measured on a scratch vault of 432 memories about one project (its own 400
// commit subjects plus 32 labelled facts) and 18 labelled queries: any shared
// word admitted a memory, so a project's common vocabulary — "written",
// "claude code", "release" — let most of the vault through, and the 0.15 gap
// admitted the rest of a flat field. Weighting the shared words, and holding a
// vector-only match closer, took precision from 27% to 33% with the same
// recall there, and from 31% to 39% on the 32 facts alone, where three answers
// that had got in on a coincidental word ("tag" in "-tags") were lost. Swept 0.3-0.9 and
// 0.05-0.15: lower LexicalShare or a wider gap gave the noise back, a higher
// share or narrower gap started dropping answers. Ranking was not the lever:
// score fusion, qwen3-embedding:0.6b, and a 4B chat model as judge were all
// measured and none ranked the answers higher.
const (
	// LexicalShare is how much of the best match's shared-word weight a memory
	// must carry before its words are evidence on their own.
	LexicalShare = 0.7
	// VectorOnlyGap is CosineGap for a memory sharing no word with the query.
	// 0.12, not 0.10, which measured 2 points more precise on the 32 facts but
	// sits exactly on a paraphrase 0.10 below the answer, the case
	// TestAMemoryFarBelowTheBestMatchIsLeftOut keeps.
	VectorOnlyGap = 0.12
)

// Evidence reports, per candidate, whether anything ties it to the query:
// enough of the query's distinctive words, a few of them backed by a vector
// close to the best match, or a vector alone that is closer still. Without
// evidence a candidate is not an answer, however it ranks among the others.
func Evidence(query string, qVec []float32, cands []Candidate) []bool {
	cos := make([]float64, len(cands))
	best := math.Inf(-1)
	for i, c := range cands {
		cos[i] = math.Inf(-1)
		// Another model's vector is no vector: cosine scores the mismatch 0,
		// which would read as a vector that disagrees with the match.
		if len(qVec) > 0 && len(c.Vec) == len(qVec) {
			cos[i] = cosine(qVec, c.Vec)
			best = math.Max(best, cos[i])
		}
	}
	lex := sharedWeight(query, cands)
	bestLex := 0.0
	for _, l := range lex {
		bestLex = math.Max(bestLex, l)
	}
	near := func(i int, gap float64) bool { return cos[i] >= MinCosine && cos[i] >= best-gap }
	out := make([]bool, len(cands))
	for i := range cands {
		switch {
		case lex[i] == 0:
			out[i] = near(i, VectorOnlyGap)
		case lex[i] >= LexicalShare*bestLex:
			out[i] = true
		case math.IsInf(cos[i], -1):
			// No vector to confirm or refute a weak match: without a runtime
			// the words are all the evidence there is, and dropping them cost
			// a keyword-only machine over a third of its answers (86% recall
			// to 53% on the same 32 facts).
			out[i] = true
		default:
			out[i] = near(i, CosineGap)
		}
	}
	return out
}

// sharedWeight is, per candidate, the summed weight of the query words it
// shares, each weighted by how few candidates share it. A word most of the
// project uses ties a memory to the query about as much as the project name
// does; a word only the answer uses is what makes it the answer.
func sharedWeight(query string, cands []Candidate) []float64 {
	var qterms []string
	seen := map[string]bool{}
	for _, t := range tokenize(query) {
		if !gateStop[t] && !seen[t] {
			seen[t] = true
			qterms = append(qterms, t)
		}
	}
	has := make([][]bool, len(cands))
	df := make([]int, len(qterms))
	for i, c := range cands {
		toks := tokenize(c.Text)
		has[i] = make([]bool, len(qterms))
		for j, q := range qterms {
			if sharesATerm([]string{q}, toks) {
				has[i][j] = true
				df[j]++
			}
		}
	}
	n := float64(len(cands))
	out := make([]float64, len(cands))
	for i := range cands {
		for j := range qterms {
			if has[i][j] {
				out[i] += math.Log(1 + n/float64(df[j]))
			}
		}
	}
	return out
}

// sharesATerm is looser than bm25's exact match on purpose. With no embedding
// model the lexical arm is the only evidence there is, and "how should I
// reply" must still find "the user prefers short replies". It is a gate, not a
// ranker: bm25 folds plain inflections only (stem), because a loose match
// there would outrank an exact one.
func sharesATerm(q, doc []string) bool {
	for _, a := range q {
		if gateStop[a] {
			continue
		}
		for _, b := range doc {
			if sameStem(a, b) {
				return true
			}
		}
	}
	return false
}

// gateStop are words a question and a memory share without being about the
// same thing: "what database do we use" and "we ship releases with argo cd"
// (#224). Kept out of the gate only, not out of stop, because stop feeds bm25
// and the LongMemEval numbers were measured with these words in.
var gateStop = map[string]bool{
	"we": true, "our": true, "us": true, "should": true, "can": true, "could": true,
	"would": true, "will": true, "where": true, "why": true, "which": true, "who": true,
	"there": true, "their": true, "they": true, "your": true, "about": true, "from": true,
}

// sameStem: equal, or one word an inflection of the other. Past a shared prefix
// of at least three letters, what is left of each word must be an inflection
// ending (own/owned, reply/replies, release/releasing, stop/stopped). A bare
// shared prefix is not enough: use/user, replies/repo, form/format share letters
// and nothing else, and each such match returned and reinforced an unrelated
// memory (#224).
func sameStem(a, b string) bool {
	if a == b {
		return true
	}
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	if n < 3 {
		return false
	}
	ta, tb := tail(a[:n], a[n:]), tail(b[:n], b[n:])
	if ta > tb {
		ta, tb = tb, ta
	}
	switch ta + "|" + tb {
	case "|d", "|ed", "|es", "|ing", "|s", "d|s", "ed|es", "ed|ing", "ed|s", "es|ing", "es|s", "ing|s":
		return true
	case "e|ed", "e|es", "e|ing", "e|s":
		// release/releasing: the stem's silent e is dropped before -ing and
		// -ed. Bare "e" against nothing is car/care, two words.
		return true
	case "ied|y", "ies|y", "ied|ies":
		return true
	}
	// configuration/configured, deploy/deployment, migrate/migration: derived
	// forms of one word. Held to a longer shared stem than inflection, because
	// -ion, -ment and -al glue onto short words that are not related
	// (art/artist, meta/metal, man/manage).
	return n >= 5 && ta != tb && wordEnding[ta] && wordEnding[tb] && ta+tb != "e"
}

// wordEnding: the endings sameStem treats as variants of one stem, the plain
// inflections plus the derivational ones. The empty ending is the stem itself.
var wordEnding = map[string]bool{
	"": true, "e": true, "s": true, "es": true, "d": true, "ed": true, "ing": true,
	"ion": true, "ions": true, "ation": true, "ations": true, "ment": true, "ments": true,
	"ism": true, "ize": true, "ized": true, "ization": true, "al": true,
}

// tail is the part of a word past the shared prefix, with a doubled final
// consonant folded away (stop/stopped) and "d" kept only after an e
// (release/released), so fin/find is not an inflection.
func tail(prefix, rest string) string {
	last := prefix[len(prefix)-1]
	if len(rest) > 2 && rest[0] == last && (rest[1:] == "ed" || rest[1:] == "ing") {
		return rest[1:]
	}
	if rest == "d" && last != 'e' {
		return "x"
	}
	return rest
}

// HybridRank fuses vector and BM25 rankings, returning candidate IDs best-first.
func HybridRank(query string, qVec []float32, cands []Candidate, k int) []string {
	fused := Fuse(query, qVec, cands)
	order := make([]int, len(cands))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool {
		if fused[order[a]] != fused[order[b]] {
			return fused[order[a]] > fused[order[b]]
		}
		return order[a] < order[b]
	})
	out := make([]string, 0, k)
	for i := 0; i < len(order) && i < k; i++ {
		out = append(out, cands[order[i]].ID)
	}
	return out
}

// bm25 scores each document against the query using Okapi BM25 with the
// candidate set as the corpus (idf derived from it). Standard k1/b. Words are
// compared by stem, so "which hotels did I book" reaches "booked a hotel".
func bm25(query string, docs []string) []float64 {
	tokenized := make([][]string, len(docs))
	for i, d := range docs {
		tokenized[i] = stems(d)
	}
	return bm25Stems(stems(query), tokenized)
}

func bm25Stems(qterms []string, docs [][]string) []float64 {
	const k1, b = 1.5, 0.75
	if len(qterms) == 0 {
		return make([]float64, len(docs))
	}

	var totalLen int
	df := map[string]int{}
	for _, toks := range docs {
		totalLen += len(toks)
		seen := map[string]bool{}
		for _, t := range toks {
			if !seen[t] {
				df[t]++
				seen[t] = true
			}
		}
	}
	n := float64(len(docs))
	avgdl := float64(totalLen) / math.Max(1, n)

	scores := make([]float64, len(docs))
	for i, toks := range docs {
		tf := map[string]int{}
		for _, t := range toks {
			tf[t]++
		}
		dl := float64(len(toks))
		var score float64
		for _, q := range qterms {
			f := float64(tf[q])
			if f == 0 {
				continue
			}
			idf := math.Log(1 + (n-float64(df[q])+0.5)/(float64(df[q])+0.5))
			score += idf * (f * (k1 + 1)) / (f + k1*(1-b+b*dl/avgdl))
		}
		scores[i] = score
	}
	return scores
}

// passageWords is the length of one passage, in the words bm25 counts. Chosen
// on half of LongMemEval-S; the other half was only scored with the choice.
const passageWords = 80

// bestPassage scores each document by its best single passage, with every
// passage of every document as the corpus. A passage is a window of words, each
// overlapping half of the one before so that an answer is never cut in two. Not
// a paragraph: the vault stores a memory on one line, so a memory's paragraphs
// are gone once the index is rebuilt, and its rank would have changed with them.
func bestPassage(query string, docs []string) []float64 {
	var passages [][]string
	var owner []int
	for i, d := range docs {
		toks := stems(d)
		for from := 0; ; from += passageWords / 2 {
			to := min(from+passageWords, len(toks))
			passages = append(passages, toks[from:to])
			owner = append(owner, i)
			if to == len(toks) {
				break
			}
		}
	}
	best := make([]float64, len(docs))
	for i, v := range bm25Stems(stems(query), passages) {
		best[owner[i]] = math.Max(best[owner[i]], v)
	}
	return best
}

// stems is tokenize with each word reduced to its stem.
func stems(s string) []string {
	toks := tokenize(s)
	for i, t := range toks {
		toks[i] = stem(t)
	}
	return toks
}

// stemOf holds the words the rules below get wrong: news, evening and embed only
// look inflected, and paste would be taken for past.
var stemOf = map[string]string{
	"news": "news", "evening": "evening", "embed": "embed",
	"paste": "paste", "pasted": "paste", "pasting": "paste",
}

// stem removes inflections, so book, books, booked and booking count as one
// word. It is the inflectional half of Porter's algorithm (steps 1 and 5, with
// Porter2's rules for -y and -ies): the derivational half would make one word
// of general and generate. The result only has to be the same string for every
// form, not a real word: release and releasing are both "releas". What decides
// whether an e belongs to the word is the shape of what precedes it, which is
// how note stays apart from not while noted joins note.
func stem(w string) string {
	if len(w) < 3 || strings.ContainsAny(w, "0123456789") {
		return w
	}
	for i := 0; i < len(w); i++ {
		if w[i] >= utf8.RuneSelf {
			return w // English rules, applied to bytes: neither fits
		}
	}
	if s, ok := stemOf[w]; ok {
		return s
	}
	if len(w) > 3 {
		switch {
		case strings.HasSuffix(w, "sses"):
			w = w[:len(w)-2]
		case strings.HasSuffix(w, "ies"), strings.HasSuffix(w, "ied"):
			if len(w) > 4 {
				w = w[:len(w)-2] // retries, retried -> retri
			} else {
				w = w[:len(w)-1] // ties -> tie
			}
		case strings.HasSuffix(w, "ss"), strings.HasSuffix(w, "us"):
		case strings.HasSuffix(w, "s"):
			w = w[:len(w)-1]
		}
	}
	if s, ok := stemOf[w]; ok {
		return s // evenings, pastes
	}
	if strings.HasSuffix(w, "eed") {
		if measure(w[:len(w)-3]) > 0 && !strings.HasSuffix(w, "ceed") {
			w = w[:len(w)-1] // agreed, but not speed or exceed
		}
	} else {
		for _, e := range [...]string{"ed", "ing"} {
			base, ok := strings.CutSuffix(w, e)
			if !ok || !hasVowel(base) {
				continue
			}
			w = base
			n := len(w)
			switch {
			case strings.HasSuffix(w, "at"), strings.HasSuffix(w, "bl"), strings.HasSuffix(w, "iz"):
				w += "e"
			case n > 3 && w[n-1] == w[n-2] && consonant(w, n-1):
				if !strings.ContainsRune("lsz", rune(w[n-1])) {
					w = w[:n-1] // stopp -> stop, but call and pass stay
				}
			case measure(w) == 1 && shortEnd(w):
				w += "e" // not(ed) -> note
			}
			break
		}
	}
	if n := len(w); n > 2 && w[n-1] == 'y' && consonant(w, n-2) {
		w = w[:n-1] + "i"
	}
	if base, ok := strings.CutSuffix(w, "e"); ok {
		if m := measure(base); m > 1 || m == 1 && !shortEnd(base) {
			w = base
		}
	}
	if strings.HasSuffix(w, "ll") && measure(w) > 1 {
		w = w[:len(w)-1] // controlled -> control
	}
	if len(w) < 3 {
		w += "e" // use, used and using, which would otherwise become "us"
	}
	return w
}

// consonant: y counts as one at the start of a word and after a vowel.
func consonant(w string, i int) bool {
	switch w[i] {
	case 'a', 'e', 'i', 'o', 'u':
		return false
	case 'y':
		return i == 0 || !consonant(w, i-1)
	}
	return true
}

func hasVowel(w string) bool {
	for i := range w {
		if !consonant(w, i) {
			return true
		}
	}
	return false
}

// measure is Porter's m: how many times a vowel is followed by a consonant,
// roughly the number of syllables that end in one.
func measure(w string) int {
	m := 0
	for i := 1; i < len(w); i++ {
		if consonant(w, i) && !consonant(w, i-1) {
			m++
		}
	}
	return m
}

// shortEnd: the word ends consonant, vowel, consonant, as not(e) and sit(e) do.
func shortEnd(w string) bool {
	n := len(w)
	return n >= 3 && consonant(w, n-1) && !consonant(w, n-2) && consonant(w, n-3) &&
		!strings.ContainsRune("wxy", rune(w[n-1]))
}

var stop = map[string]bool{
	"the": true, "a": true, "an": true, "and": true, "or": true, "of": true, "to": true,
	"in": true, "on": true, "for": true, "is": true, "are": true, "was": true, "were": true,
	"i": true, "you": true, "my": true, "me": true, "it": true, "what": true, "when": true,
	"how": true, "did": true, "do": true, "does": true, "have": true, "has": true, "with": true,
	"that": true, "this": true, "at": true, "be": true, "as": true, "by": true,
}

// tokenize splits a text into its words, dropping stopwords and single letters
// so the lexical signal is the content terms that actually distinguish
// documents. A single Chinese or Japanese character is a word, not a letter.
func tokenize(s string) []string {
	var out []string
	for _, w := range textmatch.Words(s) {
		if len(w) > 1 && !stop[w] && !loneLetter(w) {
			out = append(out, w)
		}
	}
	return out
}

func loneLetter(w string) bool {
	r, n := utf8.DecodeRuneInString(w)
	return n == len(w) && !textmatch.Unspaced(r)
}
