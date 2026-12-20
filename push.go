package ultron

import (
	"encoding/json"
	"log/slog"
	"time"
)

// This file holds what the Controller pushes to the subscribers of the
// REST interface's event stream (see restHandler), and the documents it
// shares with the REST interface. Everything is pushed under controller.mu,
// in the order it happens, so that a subscriber that took the state as of
// its subscription and then applies what is pushed misses nothing.

// The names of the pushed messages: the SSE event names.
const (
	pushState     = "state"     // the Run's state changed: a runDoc
	pushTimePoint = "timepoint" // a time point was cut: a TimePoint
	pushEvent     = "event"     // an event of the Run: an Event
	pushSegment   = "segment"   // a segment was finalized: a segmentDoc
	pushWorkers   = "workers"   // the Workers changed: a workersDoc
)

// pushNames lists the names of the pushed messages.
var pushNames = []string{pushState, pushTimePoint, pushEvent, pushSegment, pushWorkers}

// pushMessage is one encoded message of the stream.
type pushMessage struct {
	name string
	data []byte
}

// subscriberBuffer is how many messages may wait for a subscriber; one that
// falls further behind is dropped and has to subscribe again.
const subscriberBuffer = 1024

// pushHub fans messages out to the subscribers. Guarded by controller.mu.
type pushHub struct {
	subs   map[chan pushMessage]struct{}
	closed bool
}

func (h *pushHub) add() chan pushMessage {
	ch := make(chan pushMessage, subscriberBuffer)
	if h.closed {
		close(ch)
		return ch
	}
	if h.subs == nil {
		h.subs = map[chan pushMessage]struct{}{}
	}
	h.subs[ch] = struct{}{}
	return ch
}

func (h *pushHub) remove(ch chan pushMessage) {
	if _, ok := h.subs[ch]; ok {
		delete(h.subs, ch)
		close(ch)
	}
}

func (h *pushHub) send(ch chan pushMessage, m pushMessage) {
	select {
	case ch <- m:
	default:
		h.remove(ch) // too far behind
	}
}

// pushLocked sends v, encoded, to every subscriber. c.mu is held.
func (c *controller) pushLocked(name string, v any) {
	if len(c.hub.subs) == 0 {
		return
	}
	data, err := json.Marshal(v)
	if err != nil {
		slog.Error("ultron: encoding a pushed message", "name", name, "error", err)
		return
	}
	m := pushMessage{name: name, data: data}
	for ch := range c.hub.subs {
		c.hub.send(ch, m)
	}
}

// subscribe returns the channel of a new subscriber, whose first messages
// are the state and the Workers as of now. The channel is closed when the
// subscriber falls behind or the Controller stops. ok is false once the
// Controller stopped.
func (c *controller) subscribe() (ch chan pushMessage, ok bool) {
	ok = c.call(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		ch = c.hub.add()
		for _, m := range []struct {
			name string
			v    any
		}{{pushState, c.stateDocLocked(nil, time.Now())}, {pushWorkers, c.workersDocLocked()}} {
			data, err := json.Marshal(m.v)
			if err != nil {
				slog.Error("ultron: encoding a pushed message", "name", m.name, "error", err)
				continue
			}
			c.hub.send(ch, pushMessage{name: m.name, data: data})
		}
	})
	return ch, ok
}

// unsubscribe lets a subscriber go.
func (c *controller) unsubscribe(ch chan pushMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hub.remove(ch)
}

// closeHub lets every subscriber go for good.
func (c *controller) closeHub() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for ch := range c.hub.subs {
		c.hub.remove(ch)
	}
	c.hub.closed = true
}

// pushStateLocked pushes the state of the Run as of now. c.mu is held.
func (c *controller) pushStateLocked(now time.Time) {
	if len(c.hub.subs) > 0 {
		c.pushLocked(pushState, c.stateDocLocked(nil, now))
	}
}

// pushWorkers pushes the Workers. Loop goroutine only.
func (c *controller) pushWorkers() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pushWorkersLocked()
}

// pushWorkersLocked pushes the Workers. Loop goroutine only, c.mu held.
func (c *controller) pushWorkersLocked() {
	if len(c.hub.subs) > 0 {
		c.pushLocked(pushWorkers, c.workersDocLocked())
	}
}

// runDoc is the state of the Controller's latest Run.
type runDoc struct {
	// State is idle (no Run yet), running or finished.
	State runPhase `json:"state"`
	// Time is the Controller's clock when the document was made.
	Time time.Time `json:"time"`
	// Plan is the Plan of the Run; null when idle.
	Plan *planJSON `json:"plan"`
	// Report is the Report of the Run as of Time; null when idle.
	Report *Report `json:"report"`
}

// stateDocLocked returns the state of the latest Run with rep as its
// Report, or a Report made now if rep is nil. c.mu is held.
func (c *controller) stateDocLocked(rep *Report, now time.Time) runDoc {
	d := runDoc{State: c.phase, Time: now}
	if c.state != nil {
		d.Plan = encodePlan(c.state.plan)
		if rep == nil {
			rep = c.state.report(now)
		}
		d.Report = rep
	}
	return d
}

// segmentDoc is a finalized segment with the verdicts of its Stage.
type segmentDoc struct {
	Segment *SegmentReport
	// Thresholds are the verdicts of the Stage's Thresholds as of the
	// segment's finalization: judged when it is the Steady segment.
	Thresholds []ThresholdResult
}

// Worker states in workerDoc.
const (
	workerReady   = "ready"   // online, not in the Run in progress
	workerRunning = "running" // online, in the Run in progress
	workerLeft    = "left"    // left the latest Run
)

// workerDoc describes a Worker for the REST interface.
type workerDoc struct {
	WorkerStatus
	// Status is ready, running or left.
	Status string
	// LeaveReason says how a Worker that left did; empty otherwise.
	LeaveReason string
}

// workersDoc lists the Workers online and those that left the latest Run.
type workersDoc struct {
	Online []workerDoc `json:"online"`
	Left   []workerDoc `json:"left"`
}

// workersDocLocked lists the Workers. Loop goroutine only, c.mu held.
func (c *controller) workersDocLocked() workersDoc {
	d := workersDoc{Online: []workerDoc{}, Left: []workerDoc{}}
	for _, i := range c.onlineIndexes() {
		s := c.sessions[i]
		w := workerDoc{WorkerStatus: WorkerStatus{Index: s.index, Name: s.reg.name, Version: s.reg.version, JoinTime: s.joined}, Status: workerReady}
		if c.run != nil && c.state != nil {
			if info := c.state.worker(i); info != nil && info.LeaveTime.IsZero() {
				w.WorkerStatus, w.Status = *info, workerRunning
			}
		}
		d.Online = append(d.Online, w)
	}
	if c.state != nil {
		for _, info := range c.state.workerInfo {
			if !info.LeaveTime.IsZero() {
				d.Left = append(d.Left, workerDoc{WorkerStatus: *info, Status: workerLeft, LeaveReason: c.state.leftReason[info.Index]})
			}
		}
	}
	return d
}
