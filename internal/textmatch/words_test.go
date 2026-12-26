package textmatch

import (
	"slices"
	"testing"
	"unicode/utf8"
)

func TestWordsSplitsWhereEachScriptDoes(t *testing.T) {
	for in, want := range map[string][]string{
		"Retries: 3x, don't":   {"retries", "3x", "don", "t"},
		"Naïve CAFÉ":           {"naive", "cafe"},
		"Сервер в подвале":     {"сервер", "в", "подвале"},
		"सर्वर दिल्ली":         {"सर्वर", "दिल्ली"},
		"postgresを使う":          {"postgres", "を使", "使う"},
		"データベース":               {"デー", "ータ", "タベ", "ベー", "ース"},
		"猫が好き":                 {"猫", "猫が", "が好", "好", "好き"},
		"ＡＰＩ キー":               {"api", "キー"},
		"rack-12 — ok\xff yes": {"rack", "12", "ok", "yes"},
	} {
		if got := Words(in); !slices.Equal(got, want) {
			t.Errorf("Words(%q) = %q, want %q", in, got, want)
		}
	}
}

// Five letters, not five bytes: a byte prefix of two Russian letters called
// unrelated words akin, and cut the third in half.
func TestAWordIsMeasuredInLettersNotBytes(t *testing.T) {
	if Akin("сон", "сонный") || stemLike("слово", "слон") {
		t.Error("two words sharing three letters were called akin")
	}
	if !Akin("сервер", "серверы") {
		t.Error("сервер and серверы were not akin")
	}
	if s := AkinStem("серверы"); s != "серве" || !utf8.ValidString(s) {
		t.Errorf("AkinStem(серверы) = %q, want its first five letters", s)
	}
	if Subject("кот")["кот"] {
		t.Error("a three-letter word was kept as a subject, which cat would not be")
	}
}
