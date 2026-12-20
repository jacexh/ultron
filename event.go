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
	// EventWorkerJoined means a Worker joined the Run while it was going
	// on; Worker describes it.
	EventWorkerJoined
	// EventWorkerLeft means a Worker of the Run disconnected or was lost;
	// Worker describes it and Message says how it left.
	EventWorkerLeft
	// EventRebalanced means the load of the running Stage was divided anew
	// among the Workers online, after one joined or left.
	EventRebalanced
)

func (k EventKind) String() string {
	switch k {
	case EventWarning:
		return "warning"
	case EventSegmentFinalized:
		return "segment finalized"
	case EventWorkerJoined:
		return "worker joined"
	case EventWorkerLeft:
		return "worker left"
	case EventRebalanced:
		return "rebalanced"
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
	// Worker is set for EventWorkerJoined and EventWorkerLeft, and for an
	// EventWarning about one Worker: its Start Lag.
	Worker *WorkerStatus
}
