package deploycheck

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

var fromLine = regexp.MustCompile(`(?mi)^FROM\s+(?:--\S+\s+)*(\S+)`)
var digestRef = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)

// unpinnedBases returns every FROM image that is not referenced by digest.
func unpinnedBases(dockerfile string) []string {
	var bad []string
	for _, m := range fromLine.FindAllStringSubmatch(dockerfile, -1) {
		if m[1] != "scratch" && !digestRef.MatchString(m[1]) {
			bad = append(bad, m[1])
		}
	}
	return bad
}

func TestDockerfileBasesArePinnedByDigest(t *testing.T) {
	b, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if bad := unpinnedBases(string(b)); len(bad) > 0 {
		t.Fatalf("base images not pinned by digest: %s", strings.Join(bad, ", "))
	}
	if len(fromLine.FindAllString(string(b), -1)) < 2 {
		t.Fatal("expected a build and a runtime stage")
	}
}

func TestUnpinnedBaseIsDetected(t *testing.T) {
	if len(unpinnedBases("FROM golang:1.27-alpine AS b\nFROM gcr.io/distroless/static-debian12:nonroot\n")) != 2 {
		t.Fatal("tag-only bases must be reported")
	}
	if got := unpinnedBases("FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS b\n"); len(got) != 1 || got[0] != "golang:1.27-alpine" {
		t.Fatalf("a --platform flag must not hide an unpinned base: %v", got)
	}
	if len(unpinnedBases("FROM x@sha256:"+strings.Repeat("a", 64)+" AS b")) != 0 {
		t.Fatal("a digest-pinned base must pass")
	}
}
