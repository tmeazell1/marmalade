package finding

import "time"

type Severity string

const (
	Warning  Severity = "warning"
	Critical Severity = "critical"
)

type Finding struct {
	ID        string
	Source    string
	Severity  Severity
	Title     string
	Detail    string
	DedupeKey string
	FirstSeen time.Time
	LastSeen  time.Time
}
