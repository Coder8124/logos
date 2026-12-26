package scripts

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func ciOK(t *testing.T, event, needs string) (string, bool) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not installed")
	}
	cmd := exec.Command("bash", "ci-ok.sh")
	cmd.Env = append(os.Environ(), "EVENT="+event, "NEEDS="+needs)
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

func TestTheGatePassesOnlyWhenEveryJobSucceeded(t *testing.T) {
	for _, tc := range []struct {
		name, event, needs string
		pass               bool
		says               string
	}{
		{"all passed", "pull_request", `{"lint":{"result":"success"},"commits":{"result":"success"}}`, true, "2 jobs"},
		{"commits skipped on push", "push", `{"lint":{"result":"success"},"commits":{"result":"skipped"}}`, true, "2 jobs"},
		{"commits skipped on a pull request", "pull_request", `{"lint":{"result":"success"},"commits":{"result":"skipped"}}`, false, "commits: skipped"},
		{"a job failed", "push", `{"lint":{"result":"failure"}}`, false, "lint: failure"},
		{"a job was cancelled", "push", `{"test-macos":{"result":"cancelled"}}`, false, "test-macos: cancelled"},
		{"another job was skipped", "push", `{"test-macos":{"result":"skipped"}}`, false, "test-macos: skipped"},
		{"a job never reported", "push", `{"test-macos":{"result":""}}`, false, "test-macos: no result"},
		{"a job has no result at all", "push", `{"test-macos":{}}`, false, "test-macos: no result"},
		{"no jobs", "push", `{}`, false, "no jobs reported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, pass := ciOK(t, tc.event, tc.needs)
			if pass != tc.pass || !strings.Contains(out, tc.says) {
				t.Errorf("passed = %v, want %v, saying %q:\n%s", pass, tc.pass, tc.says, out)
			}
		})
	}
}

// The script only guards what the workflow hands it.
func TestTheWorkflowAsksTheGateScript(t *testing.T) {
	b, err := os.ReadFile("../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	_, job, ok := strings.Cut(string(b), "\n  ci-ok:")
	if !ok || !strings.Contains(job, "run: scripts/ci-ok.sh") || !strings.Contains(job, "if: always()") {
		t.Errorf("the ci-ok job does not always run scripts/ci-ok.sh:\n%s", job)
	}
}
