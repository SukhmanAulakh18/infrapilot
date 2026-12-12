package deploycheck

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

var (
	alertRe   = regexp.MustCompile(`(?m)^\s*- alert: (\w+)`)
	runbookRe = regexp.MustCompile(`runbook: "docs/RUNBOOK\.md#([a-z0-9-]+)"`)
	headingRe = regexp.MustCompile(`(?m)^## ([a-z0-9-]+)\s*$`)
)

// alertProblems checks that every alert names a runbook section that exists.
// An alert that wakes someone up with a dead link is worse than none.
func alertProblems(alerts, runbook string) []string {
	have := map[string]bool{}
	for _, m := range headingRe.FindAllStringSubmatch(runbook, -1) {
		have[m[1]] = true
	}
	var ps []string
	for _, blk := range strings.Split(alerts, "- alert: ")[1:] {
		name := strings.Fields(blk)[0]
		m := runbookRe.FindStringSubmatch(blk)
		switch {
		case m == nil:
			ps = append(ps, name+": no runbook annotation")
		case !have[m[1]]:
			ps = append(ps, name+": runbook section #"+m[1]+" does not exist")
		}
	}
	if len(alertRe.FindAllString(alerts, -1)) == 0 {
		ps = append(ps, "no alerts found")
	}
	return ps
}

func TestEveryAlertHasARunbookSection(t *testing.T) {
	a, err := os.ReadFile("../../deploy/prometheus/alerts.yml")
	if err != nil {
		t.Fatal(err)
	}
	r, err := os.ReadFile("../../docs/RUNBOOK.md")
	if err != nil {
		t.Fatal(err)
	}
	if ps := alertProblems(string(a), string(r)); len(ps) > 0 {
		t.Fatalf("alert/runbook problems:\n - %s", strings.Join(ps, "\n - "))
	}
}

func TestAlertRunbookCheckCanFail(t *testing.T) {
	rb := "## real-section\ntext\n"
	if len(alertProblems("- alert: A\n  annotations:\n    runbook: \"docs/RUNBOOK.md#real-section\"\n", rb)) != 0 {
		t.Fatal("a valid link must pass")
	}
	if len(alertProblems("- alert: A\n  annotations:\n    runbook: \"docs/RUNBOOK.md#missing\"\n", rb)) != 1 {
		t.Fatal("a dead link must fail")
	}
	if len(alertProblems("- alert: A\n  labels: {severity: page}\n", rb)) != 1 {
		t.Fatal("a missing runbook must fail")
	}
}
