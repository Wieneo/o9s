package resource

import "strings"

// StatusClass groups the many OpenStack status vocabularies for colouring.
type StatusClass int

const (
	ClassOK StatusClass = iota
	ClassPending
	ClassWarn
	ClassBad
	ClassInactive
)

// Classify maps a status (ACTIVE, PENDING_UPDATE, SHUTOFF, error_deleting,
// NO_MONITOR, …) onto one of five classes.
func Classify(status string) StatusClass {
	s := strings.ToUpper(status)
	switch {
	case s == "":
		return ClassOK
	case strings.HasPrefix(s, "ERROR") || strings.Contains(s, "FAIL") ||
		s == "OFFLINE" || s == "NOT FOUND" || s == "KILLED" || s == "DELETED" || s == "SOFT_DELETED" || s == "ORPHANED":
		return ClassBad
	case strings.HasPrefix(s, "PENDING") || strings.HasSuffix(s, "ING") || s == "BUILD" || s == "REBOOT" ||
		s == "HARD_REBOOT" || s == "RESIZE" || s == "VERIFY_RESIZE" || s == "MIGRATING" || s == "QUEUED" ||
		s == "BOOTING" || s == "REBUILD" || s == "UPLOADING":
		return ClassPending
	case s == "DEGRADED" || s == "DRAINING" || s == "PAUSED" || s == "SUSPENDED":
		return ClassWarn
	case s == "SHUTOFF" || s == "STOPPED" || s == "DOWN" || s == "DISABLED" || strings.HasPrefix(s, "SHELVED") ||
		s == "DEACTIVATED" || s == "INACTIVE" || s == "NO NODES":
		return ClassInactive
	}
	return ClassOK
}
