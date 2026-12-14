package service

import (
	"fmt"
	"time"
)

// Bounds on how long a request may wait for its approvals.
const (
	MinApprovalWindow     = 5 * time.Minute
	MaxApprovalWindow     = 7 * 24 * time.Hour
	DefaultApprovalWindow = time.Hour
)

// ApprovalWindowFromEnv reads INFRAPILOT_APPROVAL_WINDOW (a Go duration such as
// "24h"). Unset means one hour. A value outside 5 minutes to 7 days, or one that
// does not parse, is an error: a typo must not silently become a different window.
func ApprovalWindowFromEnv(getenv func(string) string) (time.Duration, error) {
	v := getenv("INFRAPILOT_APPROVAL_WINDOW")
	if v == "" {
		return DefaultApprovalWindow, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("INFRAPILOT_APPROVAL_WINDOW %q: %w (use for example 24h)", v, err)
	}
	if d < MinApprovalWindow || d > MaxApprovalWindow {
		return 0, fmt.Errorf("INFRAPILOT_APPROVAL_WINDOW %v must be between %v and %v", d, MinApprovalWindow, MaxApprovalWindow)
	}
	return d, nil
}
