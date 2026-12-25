package rollout

import "strings"

const outcomeWindow = 10

// RecordOutcome appends one finished rollout to a key's history and says
// whether a machine-written key should be frozen.
//
// Two failures in a row freeze the key. So do three among the last ten: a
// generator that alternates good and slightly different bad files never fails
// twice in a row, and that is what happened at Cloudflare in November 2025.
func RecordOutcome(history string, o Outcome) (next string, trip bool) {
	if o == NoOutcome {
		return history, false
	}
	next = history + string(o)
	if len(next) > outcomeWindow {
		next = next[len(next)-outcomeWindow:]
	}
	if o != Failure {
		return next, false
	}
	return next, strings.HasSuffix(next, "FF") || strings.Count(next, "F") >= 3
}
