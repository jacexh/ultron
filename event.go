package ultron

import "time"

// EventKind tells what an Event is about.
type EventKind int

const (
	// EventWarning is something that may make the figures less
	// trustworthy, or a problem of an output; Message says what.
	EventWarning EventKind = iota + 1
	// EventSegmentFinalized means a segment's figures are final; Segment
	// holds them.
	EventSegmentFinalized
)

func (k EventKind) String() string {
	switch k {
	case EventWarning:
		return "warning"
	case EventSegmentFinalized:
		return "segment finalized"
	}
	return "unknown"
}

// Event is something that happened during a Run.
type Event struct {
	Kind    EventKind
	Time    time.Time
	Message string
	// Segment is set for EventSegmentFinalized.
	Segment *SegmentReport
}
