package console

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var tokenRe = regexp.MustCompile(`(--[a-z0-9-]+):\s*(#[0-9a-fA-F]{6})\b`)

// scheme parses the hex tokens of one block of tokens.css.
func scheme(block string) map[string]string {
	m := map[string]string{}
	for _, t := range tokenRe.FindAllStringSubmatch(block, -1) {
		m[t[1]] = t[2]
	}
	return m
}

func lum(hex string) float64 {
	ch := func(s string) float64 {
		v, _ := strconv.ParseUint(s, 16, 8)
		c := float64(v) / 255
		if c <= 0.03928 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*ch(hex[1:3]) + 0.7152*ch(hex[3:5]) + 0.0722*ch(hex[5:7])
}

func ratio(a, b string) float64 {
	x, y := lum(a), lum(b)
	if x < y {
		x, y = y, x
	}
	return (x + 0.05) / (y + 0.05)
}

// Every text and boundary pairing the console draws, in both colour schemes.
func TestColourPairsMeetWCAGInBothSchemes(t *testing.T) {
	css := get(t, "/console/tokens.css").Body.String()
	i := strings.Index(css, "@media (prefers-color-scheme: light)")
	if i < 0 {
		t.Fatal("no light scheme")
	}
	dark := scheme(css[:i])
	light := scheme(css[i:])
	for k, v := range dark { // the light block overrides; anything it does not redefine stays
		if _, ok := light[k]; !ok {
			light[k] = v
		}
	}
	type pair struct {
		fg, bg string
		min    float64
		what   string
	}
	pairs := []pair{
		{"--color-ink", "--color-paper", 7, "body text"}, {"--color-ink", "--color-paper-2", 7, "text on panels"},
		{"--color-ink-2", "--color-paper-2", 4.5, "secondary text"},
		{"--color-muted", "--color-paper", 4.5, "muted text"}, {"--color-muted", "--color-paper-2", 4.5, "muted text on panels"}, {"--color-muted", "--color-field", 4.5, "placeholder on inputs"}, {"--color-ink", "--color-field", 7, "input text"}, {"--color-rule-2", "--color-field", 3, "input border"},
		{"--color-accent", "--color-paper-2", 4.5, "person names and selection"}, {"--color-accent", "--color-accent-soft", 4.5, "pending chip"},
		{"--color-accent-ink", "--color-button", 4.5, "primary button label"}, {"--color-accent-ink", "--color-accent", 3, "check mark on a done stage"},
		{"--color-accent", "--color-paper-2", 3, "done and current stage markers"}, {"--color-bad", "--color-bad-soft", 3, "blocked stage marker"},
		{"--color-cool", "--color-paper-2", 4.5, "timestamps"}, {"--color-cool", "--color-cool-soft", 4.5, "cool chip"},
		{"--color-prod", "--color-prod-soft", 4.5, "prod chip"},
		{"--color-ok", "--color-ok-soft", 4.5, "ok chip and message"}, {"--color-ok", "--color-paper-2", 4.5, "ok on panels"},
		{"--color-bad", "--color-bad-soft", 4.5, "error chip and message"}, {"--color-bad", "--color-paper-2", 4.5, "error text on panels"}, {"--color-bad", "--color-paper", 4.5, "error text on the page"},
		{"--color-ink", "--color-accent-soft", 4.5, "warning message text"},
		// non-text: focus ring, control borders, empty approval seats
		{"--color-focus", "--color-paper", 3, "focus ring"}, {"--color-rule-2", "--color-paper", 3, "control border"}, {"--color-rule-2", "--color-paper-2", 3, "seat outline on panels"},
	}
	for name, sc := range map[string]map[string]string{"dark": dark, "light": light} {
		for _, p := range pairs {
			fg, bg := sc[p.fg], sc[p.bg]
			if fg == "" || bg == "" {
				t.Errorf("%s: %s or %s is not a hex token", name, p.fg, p.bg)
				continue
			}
			if r := ratio(fg, bg); r < p.min {
				t.Errorf("%s: %s (%s on %s) is %.2f:1, needs %.1f", name, p.what, fg, bg, r, p.min)
			}
		}
	}
}

func TestContrastMathMatchesKnownValues(t *testing.T) {
	if r := ratio("#000000", "#ffffff"); math.Abs(r-21) > 0.01 {
		t.Fatalf("black on white = %.2f", r)
	}
	if r := ratio("#777777", "#ffffff"); math.Abs(r-4.48) > 0.05 {
		t.Fatalf("#777 on white = %.2f (known 4.48)", r)
	}
}
