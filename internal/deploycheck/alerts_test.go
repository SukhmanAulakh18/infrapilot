package deploycheck

import (
	"encoding/json"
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

// Every metric the alerts and the Grafana dashboard read must be exported by
// the code, or the panel and the alert are silently empty.
func TestAlertAndDashboardMetricsExist(t *testing.T) {
	var src strings.Builder
	for _, f := range []string{"../../cmd/infrapilot/main.go", "../../cmd/infrapilot-reconciler/main.go", "../metrics/metrics.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src.Write(b)
	}
	a, _ := os.ReadFile("../../deploy/prometheus/alerts.yml")
	d, err := os.ReadFile("../../deploy/prometheus/grafana-dashboard.json")
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(d) {
		t.Fatal("grafana-dashboard.json is not valid JSON")
	}
	re := regexp.MustCompile(`infrapilot_[a-z_]+`)
	for _, m := range re.FindAllString(string(a)+string(d), -1) {
		base := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(m, "_bucket"), "_sum"), "_count")
		if strings.HasPrefix(m, "infrapilot_pool_") || strings.HasPrefix(m, "infrapilot:") || strings.HasSuffix(m, "_") {
			continue // pool gauges are built from the resource name
		}
		if !strings.Contains(src.String(), base) {
			t.Errorf("%s is used by an alert or panel but never exported", m)
		}
	}
}

// The Kubernetes copies of the alerts and the dashboard must equal the sources
// the Compose profile reads, or the two deployments would alert differently.
func TestKubernetesObservabilityCopiesMatchTheSources(t *testing.T) {
	alerts, _ := os.ReadFile("../../deploy/prometheus/alerts.yml")
	rule, err := os.ReadFile("../../deploy/k8s/observability/prometheusrule.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var indented strings.Builder
	started := false
	for _, l := range strings.SplitAfter(string(alerts), "\n") {
		if strings.HasPrefix(l, "groups:") {
			started = true
		}
		if !started {
			continue
		}
		if strings.TrimSpace(l) != "" {
			indented.WriteString("  ")
		}
		indented.WriteString(l)
	}
	if !strings.Contains(string(rule), indented.String()) {
		t.Error("prometheusrule.yaml differs from alerts.yml: run python3 scripts/gen-prometheusrule.py")
	}
	a, _ := os.ReadFile("../../deploy/prometheus/grafana-dashboard.json")
	b, err := os.ReadFile("../../deploy/k8s/observability/grafana-dashboard.json")
	if err != nil || string(a) != string(b) {
		t.Error("deploy/k8s/observability/grafana-dashboard.json differs from deploy/prometheus/grafana-dashboard.json: copy it over")
	}
}
