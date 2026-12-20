// What the Run page shows, derived from the state of a Run. Only the
// Steady segment of each Stage is shown; Ramp figures go to the Report.
//
// A final segment brings its own figures. While a segment is open, its
// figures come from the time points cut in it: counts add up, and the
// "current" Throughput and percentiles are those of the latest point (the
// spec's definition of current).

import type { AttackerPoint, Distribution, Plan, Report, RunEvent, RunState, StageReport, ThresholdResult, ThresholdSpec, TimePoint, Verdict } from '../api/types'
import { type CurveStage, layout, standInLength } from './curve'
import { count, isSet, level, list, quantileName, rate, responseTime, sentence, span, timeOfDay } from './format'

const ms = (iso: string) => Date.parse(iso)

/** A time in ms, keeping the sub-millisecond digits Date.parse drops. */
function preciseMs(iso: string): number {
  const frac = /\.(\d+)/.exec(iso)?.[1] ?? ''
  return ms(iso) + ((Number(`0.${frac || '0'}`) * 1000) % 1)
}
const NS_PER_MS = 1e6

// ---------- Thresholds ----------

// The words of a Threshold are those of the Controller (Threshold.String
// and observedWords in threshold.go): keep them in step.

const pct = (r: number) => `${Number((r * 100).toFixed(3))}%`

/** A Threshold in words: "search p99 at most 60 ms", "failure ratio at most 1%". */
export function thresholdText(t: ThresholdSpec): string {
  const who = t.Attacker ? `${t.Attacker} ` : ''
  switch (t.Kind) {
    case 'quantile':
      return `${who}${quantileName(t.Quantile)} at most ${responseTime(t.Duration)}`
    case 'failure_ratio':
      return `${who}failure ratio at most ${pct(t.Value)}`
    case 'throughput':
      return `${who}throughput at least ${rate(t.Value)}`
    case 'dropped_ratio':
      return `dropped ratio at most ${pct(t.Value)}`
    case 'no_warnings':
      return 'no warnings'
    case 'custom':
      return t.Name
  }
}

/** The value a Threshold was checked against, in the words of its limit; '' when there is none. */
export function observedText(r: ThresholdResult): string {
  const v = r.Observed
  if (v === null || v === undefined) return ''
  switch (r.Spec.Kind) {
    case 'quantile':
      return responseTime(v)
    case 'failure_ratio':
    case 'dropped_ratio':
      return pct(v)
    case 'throughput':
      return rate(v)
    case 'no_warnings':
      return v === 1 ? '1 warning' : `${v} warnings`
    case 'custom':
      return String(v)
  }
}

/** Why a Threshold is not met: "search p99 is over its limit". */
function missed(t: ThresholdSpec, tense: 'is' | 'was'): string {
  const who = t.Attacker ? `${t.Attacker} ` : ''
  switch (t.Kind) {
    case 'quantile':
      return `${who || 'overall '}${quantileName(t.Quantile)} ${tense} over its limit`
    case 'failure_ratio':
      return `${who ? who : 'the '}failure ratio ${tense} over its limit`
    case 'throughput':
      return `${who ? who : ''}throughput ${tense} under its limit`
    case 'dropped_ratio':
      return `the dropped ratio ${tense} over its limit`
    case 'no_warnings':
      return 'a warning was raised'
    case 'custom':
      return `${t.Name} ${tense} not met`
  }
}

/** The verdicts of every Stage's Thresholds, or the Plan's Thresholds undecided. */
export function stageThresholds(plan: Plan | null, report: Report, i: number): ThresholdResult[] {
  const st = report.Stages?.[i]
  if (st?.Thresholds?.length) return st.Thresholds
  const specs = [...(plan?.Thresholds ?? []), ...(plan?.Stages?.[i]?.Thresholds ?? [])]
  return specs.map((Spec) => ({ Threshold: thresholdText(Spec), Spec, Verdict: 'undecided' as Verdict, Observed: null }))
}

// ---------- Time points ----------

export const pointRatio = (p: { Attacks: number; Failures: number }) => (p.Attacks > 0 ? p.Failures / p.Attacks : 0)

export const quantile = (qs: { Quantile: number; Value: number }[] | null | undefined, q: number) => qs?.find((x) => Math.abs(x.Quantile - q) < 1e-9)?.Value

/** When the Steady segment of Stage i starts, in ms; undefined before the Stage. */
function steadyStart(plan: Plan | null, report: Report, i: number): number | undefined {
  const st = report.Stages?.[i]
  if (!st) return undefined
  if (st.Steady && isSet(st.Steady.StartTime)) return preciseMs(st.Steady.StartTime)
  if (!isSet(st.StartTime)) return undefined
  return preciseMs(st.StartTime) + (plan?.Stages?.[i]?.Load.Ramp ?? st.Load.Ramp) / NS_PER_MS
}

/** The time points of Stage i whose whole period, the Interval ending at the point's Time, lies in its Steady segment. */
export function steadyPoints(plan: Plan | null, report: Report, i: number): TimePoint[] {
  const start = steadyStart(plan, report, i)
  if (start === undefined) return []
  const st = report.Stages![i]
  const endIso = st.Steady && isSet(st.Steady.EndTime) ? st.Steady.EndTime : st.EndTime
  const end = isSet(endIso) ? preciseMs(endIso) : Infinity
  return (report.TimeSeries ?? []).filter((p) => {
    const t = preciseMs(p.Time)
    return p.Stage === i && t - p.Interval / NS_PER_MS >= start && t <= end
  })
}

// ---------- The statistics table ----------

export interface Row {
  name: string
  step: boolean
  attacks: number
  /** Undefined for Steps, which have no Failure Ratio nor Throughput. */
  failureRatio?: number
  throughput?: number
  p50?: number
  p95?: number
  p99?: number
  max?: number
}

/** Response Time under the Open Model, Service Time under the Closed one. */
const responseTimes = (a: { ResponseTime: Distribution | null; ServiceTime: Distribution | null }) => a.ResponseTime ?? a.ServiceTime

function distRow(d: Distribution | null | undefined) {
  return { p50: quantile(d?.Quantiles, 0.5), p95: quantile(d?.Quantiles, 0.95), p99: quantile(d?.Quantiles, 0.99), max: d && d.Count > 0 ? d.Max : undefined }
}

function segmentRows(st: StageReport): Row[] {
  return (st.Steady?.Attackers ?? []).flatMap((a) => [
    { name: a.Name, step: false, attacks: a.Attacks, failureRatio: a.FailureRatio, throughput: a.Throughput, ...distRow(responseTimes(a)) },
    ...(a.Steps ?? []).map((s) => ({ name: s.Name, step: true, attacks: s.Count, ...distRow(s.ServiceTime) })),
  ])
}

function pointRows(points: TimePoint[]): Row[] {
  const last = points[points.length - 1]
  if (!last) return []
  const sum = <T>(f: (p: TimePoint) => T | undefined, g: (t: T) => number) => points.reduce((n, p) => n + (f(p) === undefined ? 0 : g(f(p)!)), 0)
  // Not Math.max(...): a long Run has more points than a call takes arguments.
  const maxOf = <T>(f: (p: TimePoint) => T | undefined, g: (t: T) => number) => points.reduce((n, p) => (f(p) === undefined ? n : Math.max(n, g(f(p)!))), 0)
  const attacker = (name: string) => (p: TimePoint) => p.Attackers?.find((a) => a.Name === name)
  return (last.Attackers ?? []).flatMap((a: AttackerPoint) => {
    const of = attacker(a.Name)
    const attacks = sum(of, (x) => x.Attacks)
    const failures = sum(of, (x) => x.Failures)
    const row: Row = {
      name: a.Name,
      step: false,
      attacks,
      failureRatio: attacks > 0 ? failures / attacks : 0,
      throughput: a.Throughput,
      p50: quantile(a.Quantiles, 0.5),
      p95: quantile(a.Quantiles, 0.95),
      p99: quantile(a.Quantiles, 0.99),
      max: maxOf(of, (x) => x.Max),
    }
    const steps = (a.Steps ?? []).map((s): Row => {
      const step = (p: TimePoint) => of(p)?.Steps?.find((x) => x.Name === s.Name)
      return { name: s.Name, step: true, attacks: sum(step, (x) => x.Count), p50: quantile(s.Quantiles, 0.5), p95: quantile(s.Quantiles, 0.95), p99: quantile(s.Quantiles, 0.99), max: maxOf(step, (x) => x.Max) }
    })
    return [row, ...steps]
  })
}

// ---------- One Stage ----------

export interface ChartPoint {
  /** ns since the Run started. */
  t: number
  throughput: number
  /** ms, by Attacker. */
  p99: Record<string, number | undefined>
  /** Percent. */
  failure: number
}

export interface StageView {
  index: number
  /** "20 users", "100 per second". */
  target: string
  /** The steady part has not started. */
  pending: boolean
  final: boolean
  rows: Row[]
  points: ChartPoint[]
  attackers: string[]
  /** The segment's once final; else Throughput as of the latest point, the failure ratio so far. */
  throughput?: number
  failureRatio?: number
  p99: Record<string, number | undefined>
  thresholds: ThresholdResult[]
}

export function stageView(run: RunState, i: number): StageView {
  const report = run.report!
  const st = report.Stages![i]
  const load = run.plan?.Stages?.[i]?.Load ?? st.Load
  const runStart = ms(report.StartTime)
  const points = steadyPoints(run.plan, report, i)
  const final = !!st.Steady?.Final || (run.state === 'finished' && !!st.Steady)
  const rows = final ? segmentRows(st) : pointRows(points)
  const attackers = rows.filter((r) => !r.step).map((r) => r.name)
  const last = points[points.length - 1]
  const p99: Record<string, number | undefined> = {}
  for (const r of rows) if (!r.step) p99[r.name] = r.p99
  return {
    index: i,
    target: level(load.Model, load.Model === 'closed' ? load.Concurrency : load.ArrivalRate),
    pending: steadyStart(run.plan, report, i) === undefined || (!st.Steady && points.length === 0),
    final,
    rows,
    attackers,
    points: points.map((p) => {
      const as = p.Attackers ?? []
      const attacks = as.reduce((n, a) => n + a.Attacks, 0)
      const failures = as.reduce((n, a) => n + a.Failures, 0)
      return {
        t: (ms(p.Time) - runStart) * NS_PER_MS,
        throughput: as.reduce((n, a) => n + a.Throughput, 0),
        p99: Object.fromEntries(as.map((a) => [a.Name, quantile(a.Quantiles, 0.99) === undefined ? undefined : quantile(a.Quantiles, 0.99)! / NS_PER_MS])),
        failure: attacks > 0 ? (failures / attacks) * 100 : 0,
      }
    }),
    throughput: final ? st.Steady?.Total.Throughput : last && (last.Attackers ?? []).reduce((n, a) => n + a.Throughput, 0),
    // What the Threshold is judged on: the whole steady part so far.
    failureRatio: final ? st.Steady?.Total.FailureRatio : last && pointRatio(points.flatMap((p) => p.Attackers ?? []).reduce((s, a) => ({ Attacks: s.Attacks + a.Attacks, Failures: s.Failures + a.Failures }), { Attacks: 0, Failures: 0 })),
    p99,
    thresholds: stageThresholds(run.plan, report, i),
  }
}

// ---------- The Run ----------

/** The Stage running now, or the last one that started. */
export function currentStage(report: Report): number {
  const stages = report.Stages ?? []
  let cur = 0
  stages.forEach((s, i) => {
    if (isSet(s.StartTime)) cur = i
  })
  return cur
}

/** The Stage a finished Run opens on: the first that failed, else the last that ran. */
export function initialStage(run: RunState): number {
  const report = run.report!
  if (run.state === 'finished') {
    const failed = (report.Stages ?? []).findIndex((s) => s.Thresholds?.some((t) => t.Verdict === 'failed'))
    if (failed >= 0) return failed
  }
  return currentStage(report)
}

/** The Stages for the load curve, as planned and as run so far. */
export function runCurve(run: RunState, nowMs: number): { stages: CurveStage[]; now?: number } {
  const report = run.report!
  const plan = run.plan
  const stages: CurveStage[] = (report.Stages ?? []).map((st, i) => {
    const load = plan?.Stages?.[i]?.Load ?? st.Load
    const exit = plan?.Stages?.[i]?.Exit ?? st.Exit
    const target = load.Model === 'closed' ? load.Concurrency : load.ArrivalRate
    const started = isSet(st.StartTime)
    const ended = isSet(st.EndTime)
    const status = ended || (started && run.state === 'finished') ? 'done' : started ? 'active' : 'planned'
    let length = exit.Duration || standInLength(load.Ramp)
    if (ended) length = (ms(st.EndTime) - ms(st.StartTime)) * NS_PER_MS
    else if (started) length = Math.max(exit.Duration, (nowMs - ms(st.StartTime)) * NS_PER_MS, exit.Duration ? 0 : standInLength(load.Ramp))
    return { model: load.Model, target, ramp: load.Ramp, duration: exit.Duration, attacks: exit.Attacks, length: Math.max(length, 1), status }
  })
  if (run.state !== 'running') return { stages }
  const cur = currentStage(report)
  const { ends } = layout(stages)
  const curStart = report.Stages?.[cur]?.StartTime
  const now = (cur > 0 ? ends[cur - 1] : 0) + (curStart && isSet(curStart) ? Math.max(0, (nowMs - ms(curStart)) * NS_PER_MS) : 0)
  return { stages, now }
}

export interface Conclusion {
  title: string
  tone: 'danger' | 'success' | 'accent'
  sub: string
}

const stagesText = (idx: number[]) => (idx.length === 1 ? `stage ${idx[0] + 1}` : `stages ${list(idx.map((i) => String(i + 1)))}`)

/** The Thresholds that failed, by Threshold, with the Stages they failed in. */
function failures(report: Report): { spec: ThresholdSpec; stages: number[] }[] {
  const by = new Map<string, { spec: ThresholdSpec; stages: number[] }>()
  ;(report.Stages ?? []).forEach((s, i) => {
    for (const t of s.Thresholds ?? []) {
      if (t.Verdict !== 'failed') continue
      const f = by.get(t.Threshold) ?? { spec: t.Spec, stages: [] }
      f.stages.push(i)
      by.set(t.Threshold, f)
    }
  })
  return [...by.values()]
}

const more = (n: number) => (n > 0 ? `, along with ${n} more ${n === 1 ? 'threshold' : 'thresholds'}` : '')

/** The Thresholds of the running Stage that its steady part misses so far. */
function missingNow(run: RunState): ThresholdSpec[] {
  const report = run.report!
  const i = currentStage(report)
  const points = steadyPoints(run.plan, report, i)
  const last = points[points.length - 1]
  if (!last) return []
  const row = (name: string) => last.Attackers?.find((a) => a.Name === name)
  return stageThresholds(run.plan, report, i)
    .map((r) => r.Spec)
    .filter((t) => {
      switch (t.Kind) {
        case 'quantile': {
          // Percentiles of different Attackers do not merge: only one Attacker's is checked.
          const v = t.Attacker ? quantile(row(t.Attacker)?.Quantiles, t.Quantile) : undefined
          return v !== undefined && v > t.Duration
        }
        case 'failure_ratio': {
          const as = points.flatMap((p) => (p.Attackers ?? []).filter((a) => !t.Attacker || a.Name === t.Attacker))
          return pointRatio(as.reduce((s, a) => ({ Attacks: s.Attacks + a.Attacks, Failures: s.Failures + a.Failures }), { Attacks: 0, Failures: 0 })) > t.Value
        }
        case 'throughput': {
          const v = (last.Attackers ?? []).filter((a) => !t.Attacker || a.Name === t.Attacker).reduce((n, a) => n + a.Throughput, 0)
          return points.length > 1 && v < t.Value
        }
        default:
          return false
      }
    })
}

/** The verdict and its reason, as the page's title; the Plan and progress beneath. */
export function conclusion(run: RunState, nowMs: number): Conclusion {
  const report = run.report!
  const nStages = report.Stages?.length ?? 0
  const failed = failures(report)
  const anyThreshold = (report.Stages ?? []).some((_, i) => stageThresholds(run.plan, report, i).length > 0)
  if (run.state === 'running') {
    const cur = currentStage(report)
    const planned = (run.plan?.Stages ?? []).reduce((n, s) => (n === undefined || !s.Exit.Duration ? undefined : n + s.Exit.Duration), 0 as number | undefined)
    const elapsed = (nowMs - ms(report.StartTime)) * NS_PER_MS
    const sub = `${report.Plan}, ${span(elapsed)}${planned ? ` of ${span(planned)}` : ' so far'}, stage ${cur + 1} of ${nStages}.`
    if (failed.length) return { tone: 'danger', sub, title: `Failing: ${missed(failed[0].spec, 'was')} in ${stagesText(failed[0].stages)}${more(failed.length - 1)}` }
    const now = missingNow(run)
    if (now.length) return { tone: 'danger', sub, title: `Failing: ${missed(now[0], 'is')}${more(now.length - 1)}` }
    if (steadyPoints(run.plan, report, cur).length === 0) {
      const v = stageView(run, cur)
      return { tone: 'accent', sub, title: `Ramping up: stage ${cur + 1} to ${v.target}` }
    }
    return anyThreshold ? { tone: 'success', sub, title: 'Passing so far: every threshold is met' } : { tone: 'accent', sub, title: 'Running, with no thresholds set' }
  }
  const ran = isSet(report.EndTime) ? (ms(report.EndTime) - ms(report.StartTime)) * NS_PER_MS : 0
  const sub = `${report.Plan}, ran ${span(ran)}${isSet(report.EndTime) ? `, ended ${timeOfDay(report.EndTime)}` : ''}.${report.EndDetail ? ` ${sentence(report.EndDetail)}.` : ''}`
  if (report.Verdict === 'passed') return { tone: 'success', sub, title: anyThreshold ? 'Passed: every threshold was met' : 'Passed: it completed, with no thresholds set' }
  if (failed.length) {
    const stopped = report.EndReason === 'threshold failed' ? ', so the run was stopped' : ''
    return { tone: 'danger', sub, title: `Failed: ${missed(failed[0].spec, 'was')} in ${stagesText(failed[0].stages)}${stopped}${more(failed.length - 1)}` }
  }
  switch (report.EndReason) {
    case 'aborted':
      return { tone: 'danger', sub, title: 'Failed: the run was stopped before it completed' }
    case 'too few workers':
      return { tone: 'danger', sub, title: 'Failed: too few workers were left to go on' }
    default: {
      const undecided = (report.Stages ?? []).findIndex((s) => s.Thresholds?.some((t) => t.Verdict === 'undecided'))
      if (undecided >= 0) return { tone: 'danger', sub, title: `Failed: stage ${undecided + 1} ended before its thresholds could be judged` }
      return { tone: 'danger', sub, title: 'Failed: the run did not pass' }
    }
  }
}

/** What may make the figures untrustworthy: warnings and Workers that left. */
export function alerts(report: Report): RunEvent[] {
  return (report.Events ?? []).filter((e) => e.Kind === 'warning' || e.Kind === 'worker left')
}

export const eventCount = (n: number) => `${count(n)} ${n === 1 ? 'entry' : 'entries'}`
