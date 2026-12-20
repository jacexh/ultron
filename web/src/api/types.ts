// The documents of the Controller's REST interface, as api/openapi.json
// describes them. Library types keep their Go field names; durations are
// nanoseconds; times are RFC 3339, the zero time meaning "not set".

export type Phase = 'idle' | 'running' | 'finished'
export type Verdict = 'passed' | 'failed' | 'undecided'

export interface RunState {
  state: Phase
  time: string
  plan: Plan | null
  report: Report | null
}

export interface Submission {
  plan: Plan
  expectedWorkers?: number
}

export interface MixEntry {
  Name: string
  Weight: number
}

export interface Defaults {
  plan: Plan | null
  mix: MixEntry[]
  expectedWorkers: number
}

export interface Worker {
  Index: number
  Name: string
  Version: string
  JoinTime: string
  LeaveTime: string
  VirtualUsers: number
  StartLag: number
  Status: 'ready' | 'running' | 'left'
  LeaveReason: string
}

export interface Workers {
  online: Worker[]
  left: Worker[]
}

export interface ClosedModel {
  Model: 'closed'
  Concurrency: number
  Ramp: number
  ThinkTime: number
}

export interface OpenModel {
  Model: 'open'
  ArrivalRate: number
  Ramp: number
  MaxVirtualUsers: number
}

export type LoadModel = ClosedModel | OpenModel

export interface ExitCondition {
  Duration: number
  Attacks: number
}

export type ThresholdKind = 'quantile' | 'failure_ratio' | 'throughput' | 'dropped_ratio' | 'no_warnings' | 'custom'

export interface ThresholdSpec {
  Attacker: string
  Kind: ThresholdKind
  Quantile: number
  Duration: number
  Value: number
  Name: string
  AbortOnFail: boolean
}

export interface Stage {
  Load: LoadModel
  Exit: ExitCondition
  Thresholds: ThresholdSpec[] | null
}

export interface Plan {
  Name: string
  AttackTimeout: number
  Thresholds: ThresholdSpec[] | null
  Stages: Stage[] | null
}

export interface ThresholdResult {
  Threshold: string
  Spec: ThresholdSpec
  Verdict: Verdict
  /** The value checked, in the unit of the limit (ns, ratio, per second, warnings); null when undecided or custom. */
  Observed: number | null
}

export interface QuantileValue {
  Quantile: number
  Value: number
}

export interface Distribution {
  Count: number
  Sum: number
  Min: number
  Max: number
  Mean: number
  Quantiles: QuantileValue[] | null
}

export interface StepReport {
  Name: string
  Count: number
  Failures: number
  ServiceTime: Distribution | null
  FailureServiceTime: Distribution | null
}

export interface AttackerReport {
  Name: string
  Attacks: number
  Failures: number
  FailureRatio: number
  Throughput: number
  Skipped: number
  ServiceTime: Distribution | null
  FailureServiceTime: Distribution | null
  ResponseTime: Distribution | null
  Cancelled: number
  Steps: StepReport[] | null
}

export interface TotalReport {
  Attacks: number
  Failures: number
  FailureRatio: number
  Throughput: number
  Skipped: number
  Cancelled: number
}

export interface Dropped {
  Planned: number
  Total: number
  Ratio: number
  NoVirtualUser: number
  Late: number
}

export interface SegmentReport {
  Stage: number
  Phase: 'ramp' | 'steady'
  StartTime: string
  EndTime: string
  Final: boolean
  MissingWorkers: number[] | null
  Total: TotalReport
  Attackers: AttackerReport[] | null
  Dropped: Dropped | null
}

export interface StageReport {
  Load: LoadModel
  Exit: ExitCondition
  StartTime: string
  EndTime: string
  Attacks: number
  Ramp: SegmentReport | null
  Steady: SegmentReport | null
  Thresholds: ThresholdResult[] | null
}

export type EventKind = 'warning' | 'segment finalized' | 'worker joined' | 'worker left' | 'rebalanced'

export interface WorkerStatus {
  Index: number
  Name: string
  Version: string
  JoinTime: string
  LeaveTime: string
  VirtualUsers: number
  StartLag: number
}

export interface RunEvent {
  Kind: EventKind
  Time: string
  Message: string
  Segment: SegmentReport | null
  Worker: WorkerStatus | null
}

export interface StepPoint {
  Name: string
  Count: number
  Failures: number
  Quantiles: QuantileValue[] | null
  Max: number
}

export interface AttackerPoint {
  Name: string
  Attacks: number
  Failures: number
  Throughput: number
  Quantiles: QuantileValue[] | null
  Max: number
  Skipped: number
  Steps: StepPoint[] | null
}

export interface TimePoint {
  Time: string
  Interval: number
  Stage: number
  Workers: number
  Level: number
  Attackers: AttackerPoint[] | null
  StartLag: { Max: number; Mean: number }
  /** Open Model Attacks reported Dropped during the period. */
  Dropped: number
}

export type EndReason = '' | 'completed' | 'aborted' | 'too few workers' | 'threshold failed'

export interface Report {
  Plan: string
  Labels: Record<string, string> | null
  StartTime: string
  EndTime: string
  EndReason: EndReason
  EndDetail: string
  Verdict: Verdict
  Workers: WorkerStatus[] | null
  Events: RunEvent[] | null
  Total: TotalReport
  Attackers: AttackerReport[] | null
  Stages: StageReport[] | null
  TimeSeries: TimePoint[] | null
}

export interface SegmentFinalized {
  Segment: SegmentReport
  Thresholds: ThresholdResult[] | null
}

/** What the server pushes over /api/v1/events, by SSE event name. */
export type Push =
  | { name: 'state'; data: RunState }
  | { name: 'timepoint'; data: TimePoint }
  | { name: 'event'; data: RunEvent }
  | { name: 'segment'; data: SegmentFinalized }
  | { name: 'workers'; data: Workers }
