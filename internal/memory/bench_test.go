package memory

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Coder8124/logos/internal/provider"
)

func TestNormalizeSessionIDMatchesConventions(t *testing.T) {
	// Evidence ids ("answer_<hash>") and haystack ids should compare equal when
	// they refer to the same session.
	if normalizeSessionID("answer_280352e9") != normalizeSessionID("280352e9") {
		t.Error("identical ids should match")
	}
	// A plain haystack id is unchanged.
	if normalizeSessionID("sharegpt_abc_0") != "sharegpt_abc_0" {
		t.Error("non-answer ids should pass through")
	}
}

func TestBenchResultRecall(t *testing.T) {
	r := BenchResult{N: 4, HitsAt: map[int]int{5: 3}}
	if r.RecallAt(5) != 0.75 {
		t.Errorf("recall@5 = %v, want 0.75", r.RecallAt(5))
	}
	if (BenchResult{}).RecallAt(5) != 0 {
		t.Error("empty result should be 0, not NaN")
	}
}

func TestAnAbstentionQuestionIsLeftOutOfRetrievalScoring(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input []string }
		json.NewDecoder(r.Body).Decode(&req)
		data := make([]map[string]any, len(req.Input))
		for i := range data {
			data[i] = map[string]any{"embedding": []float32{1, 0}}
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)

	question := func(id string) map[string]any {
		return map[string]any{
			"question_id": id, "question_type": "multi-session", "question": "where do I work",
			"haystack_session_ids": []string{"answer_1"}, "answer_session_ids": []string{"answer_1"},
			"haystack_sessions": [][]lmeTurn{{{Role: "user", Content: "I work in Lisbon"}}},
		}
	}
	raw, err := json.Marshal([]any{question("q1"), question("q2_abs")})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "lme.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := RunLongMemEval(provider.New("test", srv.URL, ""), "m", path, 0, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res[0].N != 1 {
		t.Errorf("scored %d questions, want only the one that has an answer", res[0].N)
	}
}

func TestAnAbstentionQuestionIsGradedOnDeclining(t *testing.T) {
	var prompt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		prompt = string(body)
		w.Write([]byte(`{"choices":[{"message":{"content":"{\"correct\":true}"}}]}`))
	}))
	t.Cleanup(srv.Close)

	in := lmeInstance{QuestionID: "q2_abs", QuestionType: "multi-session", Question: "what is my cat called",
		Answer: "You never mentioned a cat.", AnswerSessionIDs: []string{"answer_1"}}
	if _, err := judgeAnswer(provider.New("test", srv.URL, ""), "m", in, "I don't know"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "correctly decline") {
		t.Errorf("the judge was not asked whether the model declined: %s", prompt)
	}
}

func TestASampleOfQuestionsReachesTheEndOfTheFile(t *testing.T) {
	all := make([]lmeInstance, 470)
	for i := range all {
		all[i].QuestionID = fmt.Sprint(i)
	}
	got := sampleInstances(all, 100)
	if len(got) != 100 {
		t.Fatalf("sampled %d, want 100", len(got))
	}
	if last := got[99].QuestionID; last != "465" {
		t.Errorf("the last question sampled is number %s of 470, want 465", last)
	}
}
