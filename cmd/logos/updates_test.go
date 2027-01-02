package main

import (
	"strings"
	"testing"

	"github.com/Coder8124/logos/internal/session"
)

func TestTheUpdateFlagClosesAnEntryAndShowKeepsTheRealStoppingPlace(t *testing.T) {
	standIn(t, "elsewhere")
	const q = "Which tax table does the checkout use?"
	commitRulings(t, &session.Checkpoint{Project: "shop", Agent: "codex", HostSession: "conv-1",
		Task: "speed up checkout", Next: "profile the tax lookup", Questions: []string{q}})
	st, err := session.ReadStandings(vaultPath(), "shop", nil)
	if err != nil {
		t.Fatal(err)
	}
	id := st.Of(session.RefOf(session.KindQuestion, q)).ID
	out := captureStdout(t, func() {
		if err := runCheckpoint([]string{"shop", "--update", "close " + id + ": the finance export"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, id+" closed") {
		t.Errorf("the receipt does not say the question closed:\n%s", out)
	}
	page := captureStdout(t, func() {
		if err := runShow([]string{"shop"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(page, "profile the tax lookup") {
		t.Errorf("an update hid where the work stopped:\n%s", page)
	}
	if strings.Contains(page, q) || !strings.Contains(page, "1 entry later sessions replaced or closed, left out") {
		t.Errorf("show does not leave out the closed question and say so:\n%s", page)
	}
}
