package memory

import "testing"

// With no embedding model the words are all recall has, and only a-z counted as
// one: a memory in another script could be stored and never found.
func TestAMemoryInAnyScriptIsRecalledByItsOwnWords(t *testing.T) {
	for _, tc := range []struct{ name, memory, other, query string }{
		{"Russian", "сервер сборки стоит в подвале", "ключи меняем каждую неделю", "где сервер"},
		{"Japanese", "データベースは東京にあります", "返信は短いのが好きです", "データベースはどこですか"},
		{"one Japanese character", "猫が好きです", "返信は短くします", "猫"},
		{"Chinese", "我们的数据库在东京", "我们每周更换密钥", "数据库"},
		{"Korean", "데이터베이스를 매주 백업합니다", "답장은 짧게 합니다", "데이터베이스"},
		{"Hindi", "सर्वर दिल्ली में है", "जवाब छोटे रखें", "सर्वर"},
		{"accents left out", "standup is at the café on Main", "tabs over spaces", "cafe"},
		{"accents typed", "standup is at the cafe on Main", "tabs over spaces", "café"},
		{"a decomposed accent", "standup is at the cafe\u0301 on Main", "tabs over spaces", "café"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testDB(t)
			storeVec(t, db, tc.memory, Fact, 0.5, nil)
			storeVec(t, db, tc.other, Fact, 0.5, nil)
			got, err := RecallInProject(db, nil, "", tc.query, "", 5)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Text != tc.memory {
				t.Errorf("recall %q returned %v, want only %q", tc.query, texts(got), tc.memory)
			}
		})
	}
}

// Two facts naming the same tool in Japanese shared their only a-z word, so
// they read as one fact said twice and the second was merged away.
func TestTwoFactsInAnotherScriptAreNotOneFact(t *testing.T) {
	if sameFact("キャッシュはPostgresを使う", "検索はPostgresを使う") {
		t.Error("two different facts were taken for one, so the second would be lost")
	}
	if !sameFact("検索はPostgresを使う", "検索はPostgresを使う。") {
		t.Error("the same sentence was taken for two facts")
	}
}
