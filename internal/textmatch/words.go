package textmatch

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Words lowercases a text and splits it into words, in any script.
//
// The split was once a-z and 0-9 only, so a memory written in Cyrillic or
// Japanese had no words at all: with no embedding model it could be stored and
// never recalled, and two different facts in it looked like one said twice.
//
// Accents are folded, because the same person types café and cafe. Chinese,
// Japanese, Korean and Thai do not separate every word with a space, so those
// are cut into overlapping pairs of characters: a pair is the shortest piece
// that still tells one subject from another, and needs no dictionary.
func Words(s string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(Fold(strings.ToLower(s)), notWordRune) {
		if isASCII(w) {
			out = append(out, w)
			continue
		}
		// "postgresを使う" is a spaced-script word followed by an unspaced run.
		rs := []rune(w)
		for from := 0; from < len(rs); {
			to := from + 1
			for to < len(rs) && (unicode.IsMark(rs[to]) || Unspaced(rs[to]) == Unspaced(rs[from])) {
				to++
			}
			if Unspaced(rs[from]) {
				out = append(out, pairs(rs[from:to])...)
			} else {
				out = append(out, string(rs[from:to]))
			}
			from = to
		}
	}
	return out
}

// pairs cuts a run of an unspaced script into overlapping pairs. A lone Han
// character with none beside it is usually a whole word (猫 in 猫が好き), so it is
// kept as one too, or a search for it alone would never match.
func pairs(run []rune) []string {
	if len(run) == 1 {
		return []string{string(run)}
	}
	var out []string
	han := func(i int) bool { return i >= 0 && i < len(run) && unicode.Is(unicode.Han, run[i]) }
	for i := range run {
		if han(i) && !han(i-1) && !han(i+1) && !grammarPairs[string(run[i])] {
			out = append(out, string(run[i]))
		}
		if i+1 < len(run) {
			if p := string(run[i : i+2]); !grammarPairs[p] {
				out = append(out, p)
			}
		}
	}
	return out
}

// grammarPairs are the pieces nearly every sentence in the language has:
// endings, pronouns, question words. Kept, any two polite Japanese sentences
// would share a "word" and each would be recalled for the other.
var grammarPairs = set(`
	です ます でし まし ませ せん した して って てい いる いま ある あり する しま
	ない なっ から まで など では には とは こと もの これ それ この その ため よう ので
	のは のが のを れる られ さい くだ ださ ょう しょ すか たい
	私 何 今 使 行 見 言 思
	我们 你们 他们 什么 怎么 可以 这个 那个 这是 没有 一个 我們 你們 他們 什麼 怎麼 這個 個
	니다 습니 합니 입니 하는 있습 없습 에서 으로 그리 우리
`)

func set(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

// Unspaced reports a letter of a script whose words run together. Korean does
// use spaces, but glues particles onto the noun, which a whole-word comparison
// reads as a different word. The katakana long mark belongs to no script in
// Unicode, and without it データベース would break in half.
func Unspaced(r rune) bool {
	return r >= 0x0E00 && (r == 'ー' || unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana,
		unicode.Hangul, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar))
}

// notWordRune keeps marks as well as letters: the vowels of Hindi and Thai are
// marks, and dropping them cuts a word at every one.
func notWordRune(r rune) bool {
	if r < utf8.RuneSelf {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	}
	return !(unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r))
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// letters is a word's length as a reader counts it. Bytes would count a
// three-letter Russian word as six.
func letters(w string) int { return utf8.RuneCountInString(w) }

// Fold removes accents from lowercase text, however they are encoded: é as one
// character, or as an e and a combining accent, which is how macOS spells it
// in a file name.
func Fold(s string) string {
	if isASCII(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r < utf8.RuneSelf:
			b.WriteByte(byte(r))
		case r >= 0x0300 && r <= 0x036F: // a combining accent
		case r >= 0xFF01 && r <= 0xFF5E: // full-width ASCII, from a Japanese keyboard
			b.WriteRune(unicode.ToLower(r - 0xFEE0))
		default:
			if plain, ok := unaccented[r]; ok {
				b.WriteString(plain)
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// unaccented is a table because the standard library cannot decompose a
// character, and golang.org/x/text would be a dependency for this one use.
var unaccented = func() map[rune]string {
	out := map[rune]string{}
	for plain, accented := range map[string]string{
		"a": "àáâãäåāăąǎạảấầẩẫậắằẳẵặ", "c": "çćĉċč", "d": "ďđ",
		"e": "èéêëēĕėęěẹẻẽếềểễệ", "g": "ĝğġģ", "h": "ĥħ",
		"i": "ìíîïĩīĭįıǐỉị", "j": "ĵ", "k": "ķ", "l": "ĺļľŀł", "n": "ñńņňŉ",
		"o": "òóôõöøōŏőơǒọỏốồổỗộớờởỡợ", "r": "ŕŗř", "s": "śŝşšș", "t": "ţťŧț",
		"u": "ùúûüũūŭůűųưǔụủứừửữự", "w": "ŵ", "y": "ýÿŷỳỵỷỹ", "z": "źżž",
		"ss": "ß", "ae": "æ", "oe": "œ",
		"α": "ά", "ε": "έ", "η": "ή", "ι": "ίϊΐ", "ο": "ό", "υ": "ύϋΰ", "ω": "ώ", "σ": "ς",
		"е": "ёѐ", "и": "йѝ", "і": "ї", "у": "ў", "г": "ѓ", "к": "ќ",
	} {
		for _, r := range accented {
			out[r] = plain
		}
	}
	return out
}()
