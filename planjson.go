package ultron

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// This file holds the JSON form of a Plan, as the REST interface serves and
// accepts it. Like the Report's, it uses the Go names: a Plan has Name,
// AttackTimeout, Thresholds and Stages; a Stage has Load (with "Model":
// "closed" or "open", see ClosedModel.MarshalJSON), Exit and Thresholds; a
// Threshold is its ThresholdSpec. Durations are integer nanoseconds.

type planJSON struct {
	Name          string
	AttackTimeout time.Duration
	Thresholds    []ThresholdSpec
	Stages        []stageJSON
}

type stageJSON struct {
	Load       LoadModel
	Exit       ExitCondition
	Thresholds []ThresholdSpec
}

// encodePlan returns the JSON form of p; nil for a nil Plan.
func encodePlan(p *Plan) *planJSON {
	if p == nil {
		return nil
	}
	out := &planJSON{Name: p.name, AttackTimeout: p.attackTimeout, Thresholds: specsOf(p.thresholds), Stages: []stageJSON{}}
	for _, s := range p.stages {
		out.Stages = append(out.Stages, stageJSON{Load: s.Load, Exit: s.Exit, Thresholds: specsOf(s.Thresholds)})
	}
	return out
}

func specsOf(ts []Threshold) []ThresholdSpec {
	out := make([]ThresholdSpec, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.spec)
	}
	return out
}

// decodePlan builds a Plan from its JSON form. Unknown fields are refused,
// and so are custom Thresholds, which only Go code can build. The Plan is
// not validated.
func decodePlan(b []byte) (*Plan, error) {
	var v struct {
		Name          string
		AttackTimeout time.Duration
		Thresholds    []ThresholdSpec
		Stages        []json.RawMessage
	}
	if err := strictUnmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("ultron: the Plan: %w", err)
	}
	p := NewPlan(v.Name)
	p.attackTimeout = v.AttackTimeout
	ts, err := thresholdsOf(v.Thresholds)
	if err != nil {
		return nil, fmt.Errorf("%w (plan %q)", err, p.name)
	}
	p.thresholds = ts
	for i, raw := range v.Stages {
		s, err := decodeStage(raw)
		if err != nil {
			return nil, fmt.Errorf("ultron: stage %d of plan %q: %w", i, p.name, err)
		}
		p.stages = append(p.stages, s)
	}
	return p, nil
}

func decodeStage(b []byte) (Stage, error) {
	var v struct {
		Load       json.RawMessage
		Exit       exitConditionJSON
		Thresholds []ThresholdSpec
	}
	if err := strictUnmarshal(b, &v); err != nil {
		return Stage{}, err
	}
	load, err := decodeLoad(v.Load, strictUnmarshal)
	if err != nil {
		return Stage{}, err
	}
	if load == nil {
		return Stage{}, errors.New("no Load Model")
	}
	ts, err := thresholdsOf(v.Thresholds)
	if err != nil {
		return Stage{}, err
	}
	return Stage{Load: load, Exit: ExitCondition{duration: v.Exit.Duration, attacks: v.Exit.Attacks}, Thresholds: ts}, nil
}

// decodeLoad reads a Load Model as its MarshalJSON writes it, "Model"
// naming it, with unmarshal: strictUnmarshal refuses fields the model does
// not have. Null or nothing is no Load Model.
func decodeLoad(b []byte, unmarshal func([]byte, any) error) (LoadModel, error) {
	if len(b) == 0 || string(b) == "null" {
		return nil, nil
	}
	var kind struct{ Model string }
	if err := json.Unmarshal(b, &kind); err != nil {
		return nil, fmt.Errorf("the Load Model: %w", err)
	}
	switch kind.Model {
	case modelClosed:
		var m struct {
			Model string
			ClosedModel
		}
		err := unmarshal(b, &m)
		return m.ClosedModel, err
	case modelOpen:
		var m struct {
			Model string
			OpenModel
		}
		err := unmarshal(b, &m)
		return m.OpenModel, err
	}
	return nil, fmt.Errorf("unknown Load Model %q: want %q or %q", kind.Model, modelClosed, modelOpen)
}

func thresholdsOf(specs []ThresholdSpec) ([]Threshold, error) {
	out := make([]Threshold, 0, len(specs))
	for _, s := range specs {
		switch s.Kind {
		case ThresholdQuantile, ThresholdFailureRatio, ThresholdThroughput, ThresholdDroppedRatio, ThresholdNoWarnings, ThresholdCustom:
		default:
			return nil, fmt.Errorf("ultron: unknown Threshold kind %q: want %s, %s, %s, %s or %s", s.Kind,
				ThresholdQuantile, ThresholdFailureRatio, ThresholdThroughput, ThresholdDroppedRatio, ThresholdNoWarnings)
		}
		t, err := s.Threshold()
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// strictUnmarshal decodes one JSON value, refusing unknown fields and
// anything after it.
func strictUnmarshal(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("unexpected data after the JSON value")
	}
	return nil
}
