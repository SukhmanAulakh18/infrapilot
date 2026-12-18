package console

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec
}

func TestServesTheAppWithAStrictPolicy(t *testing.T) {
	rec := get(t, "/console/")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "<title>InfraPilot</title>") {
		t.Fatalf("index: %d", rec.Code)
	}
	h := rec.Header()
	csp := h.Get("Content-Security-Policy")
	for _, must := range []string{"default-src 'none'", "script-src 'self'", "style-src 'self'", "connect-src 'self'", "frame-ancestors 'none'", "base-uri 'none'", "form-action 'none'", "object-src 'none'"} {
		if !strings.Contains(csp, must) {
			t.Errorf("CSP lacks %q: %s", must, csp)
		}
	}
	for _, bad := range []string{"unsafe-inline", "unsafe-eval", "http:", "https:", "*", "data:"} {
		if strings.Contains(csp, bad) {
			t.Errorf("CSP must not contain %q: %s", bad, csp)
		}
	}
	for k, v := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer", "Cross-Origin-Resource-Policy": "same-origin"} {
		if h.Get(k) != v {
			t.Errorf("%s = %q", k, h.Get(k))
		}
	}
}

func TestEveryReferencedAssetIsServed(t *testing.T) {
	idx := get(t, "/console/").Body.String()
	for _, a := range []string{"app.css", "app.js", "tokens.css", "base.css"} {
		if rec := get(t, "/console/"+a); rec.Code != 200 || rec.Body.Len() == 0 {
			t.Errorf("%s: %d", a, rec.Code)
		}
	}
	for _, ref := range regexp.MustCompile(`(?:src|href)="([^"#]+)"`).FindAllStringSubmatch(idx, -1) {
		if strings.Contains(ref[1], "://") || strings.HasPrefix(ref[1], "//") {
			t.Errorf("index references another origin: %s", ref[1])
		}
	}
}

// The CSP would block these anyway; this keeps the source honest so a policy
// change cannot silently turn them into live vulnerabilities.
func TestSourceHasNoInjectionSinksOrInlineCode(t *testing.T) {
	idx := get(t, "/console/").Body.String()
	if regexp.MustCompile(`(?i)<script(\s[^>]*)?>\s*[^<\s]`).MatchString(idx) {
		t.Error("inline script in index.html")
	}
	if regexp.MustCompile(`(?i)<style|\sstyle=|\son[a-z]+=`).MatchString(idx) {
		t.Error("inline style or event handler attribute in index.html")
	}
	js := get(t, "/console/app.js").Body.String()
	code := regexp.MustCompile(`(?m)^\s*//.*$`).ReplaceAllString(js, "") // comments may name the sinks
	for _, sink := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function", "sessionStorage", "document.cookie", "setAttribute('style'", "setAttribute(\"style\""} {
		if strings.Contains(code, sink) {
			t.Errorf("app.js uses %s", sink)
		}
	}
	// The one allowed use of localStorage is the colour-theme choice. The token
	// must never be written there, where any script on the origin could read it.
	for _, line := range strings.Split(code, "\n") {
		if strings.Contains(line, "localStorage") && (!strings.Contains(line, "'ip-theme'") || strings.Contains(line, "token")) {
			t.Errorf("localStorage may only hold the theme: %s", strings.TrimSpace(line))
		}
	}
}

func TestStylesheetsHaveNoLiteralColoursOutsideTokens(t *testing.T) {
	for _, f := range []string{"app.css", "base.css"} {
		css := get(t, "/console/"+f).Body.String()
		css = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, "")
		if m := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|\b(rgb|rgba|hsl|hsla|oklch)\(`).FindString(css); m != "" {
			t.Errorf("%s has a literal colour %q; use a token", f, m)
		}
		if strings.Contains(css, "transition: all") || strings.Contains(css, "transition:all") {
			t.Errorf("%s uses transition: all", f)
		}
	}
	if !strings.Contains(get(t, "/console/app.css").Body.String(), "prefers-reduced-motion") && !strings.Contains(get(t, "/console/base.css").Body.String(), "prefers-reduced-motion") {
		t.Error("no reduced-motion fallback")
	}
}

func TestOnlyReadMethodsAndNoDirectoryListing(t *testing.T) {
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		rec := httptest.NewRecorder()
		Handler().ServeHTTP(rec, httptest.NewRequest(m, "/console/", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", m, rec.Code)
		}
	}
	if rec := get(t, "/console/../../go.mod"); rec.Code == 200 && strings.Contains(rec.Body.String(), "module") {
		t.Error("path traversal served a file outside the assets")
	}
	if rec := get(t, "/console/nope.txt"); rec.Code != 404 {
		t.Errorf("unknown asset: %d", rec.Code)
	}
}

func TestEmbeddedAssetsAreExactlyTheExpectedSet(t *testing.T) {
	got := map[string]bool{}
	_ = fs.WalkDir(assets, "web", func(p string, d fs.DirEntry, _ error) error {
		if !d.IsDir() {
			got[strings.TrimPrefix(p, "web/")] = true
		}
		return nil
	})
	for _, want := range []string{"index.html", "app.css", "app.js", "tokens.css", "base.css", "monitoring-grafana.jpg", "monitoring-alerts.jpg"} {
		if !got[want] {
			t.Errorf("missing %s", want)
		}
		delete(got, want)
	}
	if len(got) > 0 {
		t.Errorf("unexpected embedded files (stray secrets or scratch files?): %v", got)
	}
}

// DOM append() renders a null argument as the text "null" (a real bug this UI
// shipped once). Calls that can receive a conditional must go through h() or put().
func TestNoBareAppendWithConditionalNull(t *testing.T) {
	js := get(t, "/console/app.js").Body.String()
	for i := 0; ; {
		j := strings.Index(js[i:], ".append(")
		if j < 0 {
			break
		}
		start := i + j + len(".append(")
		depth, k := 1, start
		for ; k < len(js) && depth > 0; k++ {
			switch js[k] {
			case '(':
				depth++
			case ')':
				depth--
			}
		}
		body := topLevel(js[start : k-1])
		// the helper's own safe implementations are the only allowed users
		if regexp.MustCompile(`:\s*null\b|:\s*undefined\b`).MatchString(body) && !strings.Contains(body, "kid.nodeType") {
			t.Errorf("append() with a conditional null near: %.90s", strings.Join(strings.Fields(body), " "))
		}
		i = k
	}
}

// topLevel drops everything inside nested parentheses, brackets and braces, so
// only the arguments handed straight to append() remain. A null inside h(...)
// is skipped by h and is harmless.
func topLevel(s string) string {
	var b strings.Builder
	depth := 0
	for _, c := range s {
		switch c {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		default:
			if depth == 0 {
				b.WriteRune(c)
			}
		}
	}
	return b.String()
}

// A syntax error in the script would blank the whole console, and nothing else
// here parses it. Runs when Node is installed (CI's runners have it); a plain
// Go setup skips it.
func TestScriptParses(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "--check", "web/app.js").CombinedOutput(); err != nil {
		t.Fatalf("web/app.js does not parse:\n%s", out)
	}
}

// The console must know every status the service can end a request in, and offer adoption only for a
// resource the reconciler found but did not create. A status the page does not know renders as an unstyled chip.
func TestConsoleKnowsAdoptionAndOffersItOnlyForUnmanagedResources(t *testing.T) {
	js := get(t, "/console/app.js").Body.String()
	for _, want := range []string{"adopted: 'ok'", "adopt_failed: 'bad'", "'/adopt'", "l.state === 'unmanaged' ? confirmButton('Request adoption'"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js is missing %q", want)
		}
	}
}

// Someone who opens the console signed out must be told what it is and how to
// get a token, and the help tab must exist once signed in.
func TestSignedOutPageExplainsTheProduct(t *testing.T) {
	js := get(t, "/console/app.js").Body.String()
	for _, want := range []string{"People approve", "How a request travels", "I do not have a token", "scripts/demo.sh", "viewHelp", "An AI agent can never approve"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}

// The overview cards must be drawn from the list the page already loaded, with
// bar widths set through the CSSOM (the policy blocks style attributes).
func TestOverviewCardsUseTheLoadedListAndNoInlineStyle(t *testing.T) {
	js := get(t, "/console/app.js").Body.String()
	for _, want := range []string{"overviewCards(rows, qr.ok", "Where requests stand", "Needs a person", "seg.style.flexGrow"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if strings.Contains(js, "setAttribute('style'") || strings.Contains(js, "style:") {
		t.Error("inline style attributes are blocked by the policy")
	}
}

// Operators get an Operations page and the quota bars carry alert levels.
func TestOperationsPageAndQuotaAlertsAreWired(t *testing.T) {
	js := get(t, "/console/app.js").Body.String()
	for _, want := range []string{"viewOps", "/v1/ops", "can_view_ops", "quotaAlert(", "levelText"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}
