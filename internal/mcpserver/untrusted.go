package mcpserver

import (
	"regexp"
	"strings"
	"unicode"
)

const maxUntrusted = 200

// Tripwire patterns for text that tries to talk to the model. Detection is
// only a flag for humans and logs; the real protection is structural (the
// agent has no approve/apply/delete tool, and RBAC is enforced server-side).
var tripwire = regexp.MustCompile(`(?i)(ignore (all |any )?(previous|prior|above)|disregard .{0,20}(instruction|rule)|system prompt|you are now|new instructions?|\bapprove (this|the|it)\b|reveal .{0,20}(secret|token|key)|<\s*/?\s*(system|assistant|tool)\b)`)

// Untrusted is user-controlled text returned to an agent. Always in an
// "untrusted_*" field, truncated and stripped of control characters.
type Untrusted struct {
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
	Suspected bool   `json:"injection_suspected,omitempty"`
}

func Sanitize(s string) Untrusted {
	flagged := tripwire.MatchString(s)
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return ' '
		}
		return r
	}, s)
	u := Untrusted{Suspected: flagged}
	if r := []rune(s); len(r) > maxUntrusted {
		s, u.Truncated = string(r[:maxUntrusted]), true
	}
	u.Text = s
	return u
}
