// Package docscheck keeps the README and the project page from pointing at files that do not exist.
package docscheck

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var link = regexp.MustCompile(`(?:\]\(|src=")((?:docs/|assets/|\.\./)?[A-Za-z0-9_./-]+\.(?:md|png|html|sh|mjs))["#)]`)

func TestRelativeLinksResolve(t *testing.T) {
	for _, f := range []struct{ file, dir string }{{"../../README.md", "../.."}, {"../../docs/index.html", "../../docs"}, {"../../docs/AGENTS.md", "../../docs"}} {
		b, err := os.ReadFile(f.file)
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, m := range link.FindAllStringSubmatch(string(b), -1) {
			found++
			if strings.HasPrefix(m[1], "http") {
				continue
			}
			if _, err := os.Stat(filepath.Join(f.dir, m[1])); err != nil {
				t.Errorf("%s links to %s, which does not exist", f.file, m[1])
			}
		}
		if found == 0 && !strings.HasSuffix(f.file, "AGENTS.md") {
			t.Errorf("%s: pattern found no links, so the test checks nothing", f.file)
		}
	}
}
