package ultron

import (
	"errors"
	"fmt"
	"time"
)

// Plan is a complete load test made of ordered Stages.
type Plan struct {
	name   string
	stages []Stage
}

// Stage is one part of a Plan, defined by a Load Model and an Exit Condition.
type Stage struct {
	Load LoadModel
	Exit ExitCondition
}

// LoadModel describes how load is applied. The set is closed: ClosedModel is
// the only one so far.
type LoadModel interface {
	isLoadModel()
}

// ClosedModel applies load with a fixed number of concurrent Virtual Users;
// each Virtual User starts its next Attack only after the previous one
// completed.
type ClosedModel struct {
	// Concurrency is the number of active Virtual Users across the whole Mix.
	Concurrency int
}

func (ClosedModel) isLoadModel() {}

// ExitCondition ends a Stage. The zero value never ends it.
type ExitCondition struct {
	duration time.Duration
}

// ExitAfter ends the Stage once d has passed since the Stage started.
func ExitAfter(d time.Duration) ExitCondition {
	return ExitCondition{duration: max(d, 0)}
}

// NewPlan returns an empty Plan with the given name.
func NewPlan(name string) *Plan {
	return &Plan{name: name}
}

// Name returns the name of the Plan.
func (p *Plan) Name() string {
	return p.name
}

// AddStages appends Stages to the Plan.
func (p *Plan) AddStages(stages ...Stage) {
	p.stages = append(p.stages, stages...)
}

// Stages returns the Stages of the Plan in order.
func (p *Plan) Stages() []Stage {
	return append([]Stage(nil), p.stages...)
}

// validateForRun rejects a Plan that a one-shot Run cannot carry out.
func (p *Plan) validateForRun() error {
	if p == nil {
		return errors.New("ultron: the Plan is nil")
	}
	switch len(p.stages) {
	case 0:
		return fmt.Errorf("ultron: plan %q has no Stage", p.name)
	case 1:
	default:
		return fmt.Errorf("ultron: plan %q has %d Stages; only a single Stage is supported so far", p.name, len(p.stages))
	}
	for i, s := range p.stages {
		closed, ok := s.Load.(ClosedModel)
		if !ok {
			return fmt.Errorf("ultron: stage %d of plan %q has no Load Model", i, p.name)
		}
		if closed.Concurrency <= 0 {
			return fmt.Errorf("ultron: stage %d of plan %q: Concurrency must be positive, got %d", i, p.name, closed.Concurrency)
		}
		if s.Exit.duration <= 0 {
			return fmt.Errorf("ultron: stage %d of plan %q has no Exit Condition, so a one-shot Run would never end", i, p.name)
		}
	}
	return nil
}
