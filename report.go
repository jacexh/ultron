package ultron

import "time"

// Report is the aggregated result of a Run.
type Report struct {
	// Plan is the name of the Plan that ran.
	Plan string
	// StartTime is when the load started.
	StartTime time.Time
	// EndTime is when the Exit Condition was met. Attacks in progress at
	// that moment are still completed and counted.
	EndTime time.Time
	// Attackers has one row per Attacker of the Mix, in Mix order.
	Attackers []AttackerReport
}

// AttackerReport is the row of one Attacker.
type AttackerReport struct {
	Name string
	// Attacks is the number of completed Attacks, successful or not.
	Attacks uint64
	// Failures is the number of Attacks that returned an error.
	Failures uint64
	// FailureRatio is Failures / Attacks, or 0 when there was no Attack.
	FailureRatio float64
	// Throughput is completed Attacks per second over EndTime - StartTime,
	// successful or not.
	Throughput float64
	// ServiceTime is the distribution of the Service Time of the
	// successful Attacks.
	ServiceTime *Distribution
}
