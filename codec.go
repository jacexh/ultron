package ultron

import (
	"fmt"
	"time"

	pb "github.com/jacexh/ultron/v3/internal/ultronpb"
)

// This file translates the messages between Controller and Worker to and
// from their protobuf form. Distributions travel as the sketch library's own
// binary encoding.

func encodeWorkerMessage(m workerMessage) *pb.WorkerMessage {
	switch {
	case m.register != nil:
		r := m.register
		reg := &pb.Registration{ProtocolVersion: uint32(r.protocolVersion), UltronVersion: r.version, MixFingerprint: r.fingerprint, Name: r.name}
		for _, a := range r.attackers {
			reg.Attackers = append(reg.Attackers, &pb.AttackerWeight{Name: a.name, Weight: a.weight})
		}
		return &pb.WorkerMessage{Body: &pb.WorkerMessage_Register{Register: reg}}
	case m.stats != nil:
		return &pb.WorkerMessage{Body: &pb.WorkerMessage_Stats{Stats: encodeStatsReport(m.stats)}}
	}
	return &pb.WorkerMessage{Body: &pb.WorkerMessage_Heartbeat{Heartbeat: &pb.Heartbeat{}}}
}

func decodeWorkerMessage(m *pb.WorkerMessage) (workerMessage, error) {
	switch b := m.GetBody().(type) {
	case *pb.WorkerMessage_Register:
		r := b.Register
		reg := &registration{protocolVersion: int(r.GetProtocolVersion()), version: r.GetUltronVersion(), fingerprint: r.GetMixFingerprint(), name: r.GetName()}
		for _, a := range r.GetAttackers() {
			reg.attackers = append(reg.attackers, attackerWeight{name: a.GetName(), weight: a.GetWeight()})
		}
		return workerMessage{register: reg}, nil
	case *pb.WorkerMessage_Stats:
		rep, err := decodeStatsReport(b.Stats)
		return workerMessage{stats: rep}, err
	case *pb.WorkerMessage_Heartbeat:
		return workerMessage{heartbeat: true}, nil
	}
	return workerMessage{}, fmt.Errorf("ultron: unknown message from a Worker: %T", m.GetBody())
}

func encodeControllerMessage(m controllerMessage) *pb.ControllerMessage {
	switch {
	case m.welcome != nil:
		w := m.welcome
		return &pb.ControllerMessage{Body: &pb.ControllerMessage_Welcome{Welcome: &pb.Welcome{
			Index: int64(w.index), ReportInterval: int64(w.reportInterval),
			StepLimit: int64(w.stepLimit), CategoryLimit: int64(w.categoryLimit), MetricLimit: int64(w.metricLimit),
			CleanupTimeout: int64(w.cleanupTimeout), LateTolerance: int64(w.lateTolerance), AbortTimeout: int64(w.abortTimeout),
			FinalizeTimeout: int64(w.finalizeTimeout), LossTimeout: int64(w.lossTimeout),
		}}}
	case m.reject != nil:
		return &pb.ControllerMessage{Body: &pb.ControllerMessage_Reject{Reject: &pb.Rejection{Reason: m.reject.reason}}}
	case m.share != nil:
		s := m.share
		model := pb.LoadModel_LOAD_MODEL_CLOSED
		if s.open {
			model = pb.LoadModel_LOAD_MODEL_OPEN
		}
		return &pb.ControllerMessage{Body: &pb.ControllerMessage_Share{Share: &pb.StageShare{
			Run: s.run, Stage: int64(s.stage), Model: model, From: int64(s.from), To: int64(s.to),
			FromRate: s.fromRate, ToRate: s.toRate, MaxVirtualUsers: int64(s.maxVUs), Ramp: int64(s.ramp),
			ThinkTime: int64(s.thinkTime), AttackTimeout: int64(s.attackTimeout), Elapsed: int64(s.elapsed),
		}}}
	case m.stop != nil:
		return &pb.ControllerMessage{Body: &pb.ControllerMessage_Stop{Stop: &pb.Stop{Abort: m.stop.abort}}}
	case m.runEnd != nil:
		return &pb.ControllerMessage{Body: &pb.ControllerMessage_RunEnd{RunEnd: &pb.RunEnd{Run: m.runEnd.run}}}
	}
	return &pb.ControllerMessage{Body: &pb.ControllerMessage_Heartbeat{Heartbeat: &pb.Heartbeat{}}}
}

func decodeControllerMessage(m *pb.ControllerMessage) (controllerMessage, error) {
	switch b := m.GetBody().(type) {
	case *pb.ControllerMessage_Welcome:
		w := b.Welcome
		return controllerMessage{welcome: &welcome{
			index: int(w.GetIndex()), reportInterval: time.Duration(w.GetReportInterval()),
			stepLimit: int(w.GetStepLimit()), categoryLimit: int(w.GetCategoryLimit()), metricLimit: int(w.GetMetricLimit()),
			cleanupTimeout: time.Duration(w.GetCleanupTimeout()), lateTolerance: time.Duration(w.GetLateTolerance()),
			abortTimeout: time.Duration(w.GetAbortTimeout()), finalizeTimeout: time.Duration(w.GetFinalizeTimeout()),
			lossTimeout: time.Duration(w.GetLossTimeout()),
		}}, nil
	case *pb.ControllerMessage_Reject:
		return controllerMessage{reject: &rejection{reason: b.Reject.GetReason()}}, nil
	case *pb.ControllerMessage_Share:
		s := b.Share
		return controllerMessage{share: &stageShare{
			run: s.GetRun(), stage: int(s.GetStage()), open: s.GetModel() == pb.LoadModel_LOAD_MODEL_OPEN,
			from: int(s.GetFrom()), to: int(s.GetTo()), fromRate: s.GetFromRate(), toRate: s.GetToRate(),
			maxVUs: int(s.GetMaxVirtualUsers()), ramp: time.Duration(s.GetRamp()), thinkTime: time.Duration(s.GetThinkTime()),
			attackTimeout: time.Duration(s.GetAttackTimeout()), elapsed: time.Duration(s.GetElapsed()),
		}}, nil
	case *pb.ControllerMessage_Stop:
		return controllerMessage{stop: &stopOrder{abort: b.Stop.GetAbort()}}, nil
	case *pb.ControllerMessage_RunEnd:
		return controllerMessage{runEnd: &runEnd{run: b.RunEnd.GetRun()}}, nil
	case *pb.ControllerMessage_Heartbeat:
		return controllerMessage{heartbeat: true}, nil
	}
	return controllerMessage{}, fmt.Errorf("ultron: unknown message from the Controller: %T", m.GetBody())
}

func encodeSegment(k segmentKey) *pb.SegmentKey {
	return &pb.SegmentKey{Stage: int64(k.stage), Phase: pb.Phase(k.phase)}
}

func decodeSegment(k *pb.SegmentKey) segmentKey {
	return segmentKey{stage: int(k.GetStage()), phase: Phase(k.GetPhase())}
}

func encodeStatsReport(r *statsReport) *pb.StatsReport {
	out := &pb.StatsReport{
		Run: r.run, Seq: r.seq, Covers: int64(r.covers), Warnings: r.warnings, VirtualUsers: int64(r.virtualUsers),
		StartLag: &pb.LagStats{Count: r.startLag.count, Sum: int64(r.startLag.sum), Max: int64(r.startLag.max)},
	}
	for k, st := range r.stats {
		out.Stats = append(out.Stats, &pb.StatsEntry{Segment: encodeSegment(k.segment), Attacker: k.attacker, Step: k.step, Stats: encodeAttackStats(st)})
	}
	for _, k := range r.finished {
		out.Finished = append(out.Finished, encodeSegment(k))
	}
	for k, c := range r.open {
		out.Open = append(out.Open, &pb.OpenCounts{Segment: encodeSegment(k), Planned: c.planned, NoVirtualUser: c.noVirtualUser, Late: c.late})
	}
	return out
}

func decodeStatsReport(r *pb.StatsReport) (*statsReport, error) {
	lag := r.GetStartLag()
	out := &statsReport{
		run: r.GetRun(), seq: r.GetSeq(), covers: time.Duration(r.GetCovers()), warnings: r.GetWarnings(),
		virtualUsers: int(r.GetVirtualUsers()), stats: statsSet{}, open: map[segmentKey]*openCounts{},
		startLag: lagStats{count: lag.GetCount(), sum: time.Duration(lag.GetSum()), max: time.Duration(lag.GetMax())},
	}
	for _, e := range r.GetStats() {
		st, err := decodeAttackStats(e.GetStats())
		if err != nil {
			return nil, err
		}
		out.stats[statKey{segment: decodeSegment(e.GetSegment()), attacker: e.GetAttacker(), step: e.GetStep()}] = st
	}
	for _, k := range r.GetFinished() {
		out.finished = append(out.finished, decodeSegment(k))
	}
	for _, c := range r.GetOpen() {
		out.open[decodeSegment(c.GetSegment())] = &openCounts{planned: c.GetPlanned(), noVirtualUser: c.GetNoVirtualUser(), late: c.GetLate()}
	}
	return out, nil
}

func encodeAttackStats(s *attackStats) *pb.AttackStats {
	out := &pb.AttackStats{
		Attacks: s.attacks, Failures: s.failures, Skipped: s.skipped, Cancelled: s.cancelled,
		Service: encodeDistribution(s.service), Failed: encodeDistribution(s.failed), Response: encodeDistribution(s.response),
		Categories: s.categories, Counters: s.counters,
	}
	if len(s.observed) > 0 {
		out.Observed = make(map[string]*pb.ValueDistribution, len(s.observed))
		for name, d := range s.observed {
			out.Observed[name] = &pb.ValueDistribution{Sketch: encodeSketch(d.sketch), Count: d.count, Sum: d.sum, Min: d.min, Max: d.max}
		}
	}
	return out
}

func decodeAttackStats(s *pb.AttackStats) (*attackStats, error) {
	out := &attackStats{attacks: s.GetAttacks(), failures: s.GetFailures(), skipped: s.GetSkipped(), cancelled: s.GetCancelled()}
	var err error
	if out.service, err = decodeDistribution(s.GetService()); err != nil {
		return nil, err
	}
	if out.service == nil {
		out.service = newDistribution()
	}
	if out.failed, err = decodeDistribution(s.GetFailed()); err != nil {
		return nil, err
	}
	if out.response, err = decodeDistribution(s.GetResponse()); err != nil {
		return nil, err
	}
	if len(s.GetCategories()) > 0 {
		out.categories = s.GetCategories()
	}
	if len(s.GetCounters()) > 0 {
		out.counters = s.GetCounters()
	}
	for name, d := range s.GetObserved() {
		sk, err := decodeSketch(d.GetSketch())
		if err != nil {
			return nil, fmt.Errorf("ultron: decoding metric %q: %w", name, err)
		}
		if out.observed == nil {
			out.observed = map[string]*ValueDistribution{}
		}
		out.observed[name] = &ValueDistribution{sketch: sk, count: d.GetCount(), sum: d.GetSum(), min: d.GetMin(), max: d.GetMax()}
	}
	return out, nil
}

// encodeDistribution encodes d; nil stays nil.
func encodeDistribution(d *Distribution) *pb.Distribution {
	if d == nil {
		return nil
	}
	return &pb.Distribution{Sketch: encodeSketch(d.sketch), Count: d.count, Sum: int64(d.sum), Min: int64(d.min), Max: int64(d.max)}
}

func decodeDistribution(d *pb.Distribution) (*Distribution, error) {
	if d == nil {
		return nil, nil
	}
	sk, err := decodeSketch(d.GetSketch())
	if err != nil {
		return nil, err
	}
	return &Distribution{sketch: sk, count: d.GetCount(), sum: time.Duration(d.GetSum()), min: time.Duration(d.GetMin()), max: time.Duration(d.GetMax())}, nil
}
