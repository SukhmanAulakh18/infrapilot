package limits

import (
	"math"
	"os"
	"strings"
	"testing"
)

func TestDefaultsAreValid(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestShippedExampleParsesAndHasNoWarnings(t *testing.T) {
	b, err := os.ReadFile("../../deploy/examples/limits.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if w := c.Warnings(); len(w) != 0 {
		t.Fatalf("the example we ship should be warning-free: %v", w)
	}
}

func TestParseRejectsBadFiles(t *testing.T) {
	good := `{"watermark":0.8,"tiers":{"A":{"max_partitions":4,"max_retention_days":7,"max_redis_memory_gb":2,"weight":1,"quota":{}}},"prices":{}}`
	if _, err := Parse([]byte(good)); err != nil {
		t.Fatalf("baseline must parse: %v", err)
	}
	cases := map[string]string{
		// typo in an OPTIONAL field: only strict parsing catches it, since every
		// required field is also validated
		"unknown field (typo)":  strings.Replace(good, `"prices":{}`, `"prices":{"storage_gb_mnth":5}`, 1),
		"trailing data":         good + ` {}`,
		"watermark zero":        strings.Replace(good, `0.8`, `0`, 1),
		"watermark above one":   strings.Replace(good, `0.8`, `1.5`, 1),
		"no tiers":              `{"watermark":0.8,"tiers":{}}`,
		"zero weight":           strings.Replace(good, `"weight":1`, `"weight":0`, 1),
		"negative quota":        strings.Replace(good, `"quota":{}`, `"quota":{"kafka_gb":-1}`, 1),
		"zero partitions":       strings.Replace(good, `"max_partitions":4`, `"max_partitions":0`, 1),
		"negative price":        strings.Replace(good, `"prices":{}`, `"prices":{"storage_gb_month":-1}`, 1),
		"used above capacity":   strings.Replace(good, `"tiers"`, `"cluster":{"kafka":{"capacity_gb":10,"used_gb":11}},"tiers"`, 1),
		"used without capacity": strings.Replace(good, `"tiers"`, `"cluster":{"redis":{"used_gb":5}},"tiers"`, 1),
		"not json":              `watermark: 0.8`,
	}
	for name, in := range cases {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestValidateReportsEveryProblemAtOnce(t *testing.T) {
	c := Default()
	c.Watermark = 2
	c.Prices.MemoryGBMonth = math.NaN()
	tr := c.Tiers["A"]
	tr.Weight = 0
	c.Tiers["A"] = tr
	err := c.Validate()
	if err == nil || !strings.Contains(err.Error(), "3 problem") {
		t.Fatalf("want all 3 problems in one error, got %v", err)
	}
}

func TestWarningsFlagUntrackedPoolsAndQuotasThatCanNeverBind(t *testing.T) {
	c := Default() // no capacity at all
	if len(c.Warnings()) != 4 {
		t.Fatalf("each untracked pool must warn: %v", c.Warnings())
	}
	c.Cluster.Kafka.CapacityGB = 100 // tier quotas are 4000 / 1000
	var hit bool
	for _, w := range c.Warnings() {
		if strings.Contains(w, "can never bind") {
			hit = true
		}
	}
	if !hit {
		t.Fatalf("quota above whole-cluster capacity must warn: %v", c.Warnings())
	}
}

func TestShippedExampleLimitsAreMarkedIllustrative(t *testing.T) {
	for _, f := range []string{"../../deploy/examples/limits.json", "../../deploy/compose/limits.json"} {
		c, err := Load(f)
		if err != nil || !c.Illustrative {
			t.Errorf("%s must carry \"illustrative\": true until its numbers are measured (err %v)", f, err)
		}
	}
	if !Default().Illustrative {
		t.Error("the built-in defaults are not measurements either")
	}
}
