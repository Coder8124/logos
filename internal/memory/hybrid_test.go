package memory

import (
	"slices"
	"strings"
	"testing"
)

func TestAWordInAnotherInflectionStillMatches(t *testing.T) {
	docs := []string{"the user cancelled a flight", "the user booked a hotel in Lisbon"}
	got := bm25("which hotels did I book", docs)
	if got[1] <= 0 || got[0] != 0 {
		t.Errorf("scores = %v, want only the booked hotel to match", got)
	}
}

func TestInflectionsOfOneWordShareAStemAndOtherWordsDoNot(t *testing.T) {
	for _, same := range [][]string{
		{"book", "books", "booked", "booking"},
		{"release", "releases", "released", "releasing"},
		{"stop", "stops", "stopped", "stopping"},
		{"retry", "retries", "retried", "retrying"},
		{"call", "calls", "called", "calling"},
		{"pass", "passes", "passed", "passing"},
		{"add", "adds", "added", "adding"},
		{"use", "uses", "used", "using"},
		{"set", "sets", "setting", "settings"},
		{"meet", "meeting", "meetings"},
		{"build", "building", "buildings"},
		{"string", "strings"},
		{"speed", "speeds"},
		{"movie", "movies"},
		{"cookie", "cookies"},
		{"embed", "embeds", "embedded", "embedding", "embeddings"},
		{"control", "controls", "controlled", "controlling"},
		{"cancel", "canceled", "cancelled", "cancelling"},
		{"note", "notes", "noted"},
		{"plan", "plans", "planned", "planning"},
		{"paste", "pastes", "pasted", "pasting"},
	} {
		for _, w := range same[1:] {
			if stem(w) != stem(same[0]) {
				t.Errorf("stem(%q) = %q, but stem(%q) = %q", w, stem(w), same[0], stem(same[0]))
			}
		}
	}
	for _, apart := range [][2]string{{"1200", "1201"}, {"class", "clad"}, {"need", "nee"}, {"port", "post"},
		{"note", "not"}, {"site", "sit"}, {"plane", "plan"}, {"care", "car"}, {"rate", "rat"}, {"paste", "past"},
		{"news", "new"}, {"state", "stats"}, {"evening", "even"}, {"string", "str"}} {
		if stem(apart[0]) == stem(apart[1]) {
			t.Errorf("%q and %q share the stem %q", apart[0], apart[1], stem(apart[0]))
		}
	}
}

func TestAnAnswerBuriedInALongTextOutranksItsWordsScatteredInAShorterOne(t *testing.T) {
	filler := strings.Repeat("We talked about gardening, soup and the weather for a while. ", 60)
	buried := filler + "The staging database password rotates every Friday. " + filler
	gap := strings.Repeat("Nothing else happened there today. ", 30)
	scattered := "The staging area was muddy. " + gap + "A database lecture ran long. " + gap + "Friday was quiet, no password needed."
	cands := []Candidate{{ID: "scattered", Text: scattered}, {ID: "buried", Text: buried}}

	whole := bm25("staging database password Friday", []string{scattered, buried})
	if whole[1] >= whole[0] {
		t.Fatalf("whole-text scores = %v; the fixture no longer buries the answer", whole)
	}
	best := bestPassage("staging database password Friday", []string{scattered, buried})
	if best[1] <= best[0] {
		t.Errorf("best-passage scores = %v, want the text holding the answer in one place first", best)
	}
	if got := Fuse("staging database password Friday", nil, cands); got[1] < got[0] {
		t.Errorf("fused scores = %v, want the buried answer to at least draw level", got)
	}
}

func TestFirstByMeaningAndLowByWordsBeatsMiddlingInBoth(t *testing.T) {
	// "first" is the nearest vector and the weakest word match of ten;
	// "middling" is fifth in both arms.
	q := []float32{1, 0}
	var cands []Candidate
	for i := 0; i < 10; i++ {
		cands = append(cands, Candidate{ID: "other", Vec: []float32{1, 0.1 * float32(i+1)}})
	}
	words := []int{9, 0, 1, 2, 4, 3, 5, 6, 7, 8} // each candidate's place by words
	for i, place := range words {
		cands[i].Text = "deploy" + strings.Repeat(" filler", 2*place)
	}
	cands[0].ID, cands[4].ID = "first", "middling"
	got := Fuse("deploy", q, cands)
	if got[0] <= got[4] {
		t.Errorf("first by meaning scored %.3f, middling in both scored %.3f", got[0], got[4])
	}
}

func TestATextWithNoQueryWordGetsNothingFromTheWordArms(t *testing.T) {
	got := Fuse("deploy", nil, []Candidate{{Text: "gardening\n\nsoup"}, {Text: "we deploy on Friday"}, {Text: ""}})
	if got[0] != 0 || got[1] != 1 || got[2] != 0 {
		t.Errorf("scores = %v, want [0 1 0]", got)
	}
}

func TestAMemoryRanksTheSameOnceTheVaultHasPutItOnOneLine(t *testing.T) {
	// The vault stores a memory on one line, so what is indexed after a rebuild
	// has lost the paragraphs the original was written with.
	docs := []string{
		strings.Repeat("Notes about gardening and soup.\n\n", 40) + "The staging password rotates on Friday.",
		"The staging area was muddy.\n\nThe password lecture ran long.",
		"Friday was quiet.",
	}
	var before, after []Candidate
	for _, d := range docs {
		before = append(before, Candidate{Text: d})
		after = append(after, Candidate{Text: oneLine(d)})
	}
	a, b := Fuse("staging password Friday", nil, before), Fuse("staging password Friday", nil, after)
	if !slices.Equal(a, b) {
		t.Errorf("scores = %v before the rebuild and %v after", a, b)
	}
}

func TestTwoCandidatesThatMatchEquallyWellScoreTheSame(t *testing.T) {
	c := Candidate{Text: "deploy on Friday", Vec: []float32{1, 0}}
	got := Fuse("deploy", []float32{1, 0}, []Candidate{c, c, {Text: "deploy", Vec: []float32{0, 1}}, c})
	if got[0] != got[1] || got[1] != got[3] {
		t.Errorf("scores = %v, want the three identical candidates level", got)
	}
}

func TestOfTwoMemoriesThatMatchEquallyWellTheFresherIsRecalledFirst(t *testing.T) {
	for _, stale := range []string{"deploy on Friday", "deploy on Monday"} {
		db := testDB(t)
		for _, text := range []string{"deploy on Friday", "deploy on Monday"} {
			if _, err := Store(db, nil, "", &Memory{Text: text, Kind: Fact, Confidence: 0.9}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(`UPDATE memories SET created = created - 31536000, last_used = 0 WHERE text = ?`, stale); err != nil {
			t.Fatal(err)
		}
		got, err := Recall(db, nil, "", "deploy", 5)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[1].Text != stale {
			t.Errorf("recalled %+v, want both, with the stale %q last", got, stale)
		}
	}
}
