// The plan form's values, and how they map to and from a Plan. The form
// speaks in minutes, seconds, milliseconds and percentages; a Plan in
// nanoseconds and ratios.

import type { Plan, Stage, ThresholdSpec } from '../api/types'

export type Model = 'closed' | 'open'

export interface StageForm {
  key: number
  model: Model
  /** Concurrency or Arrival Rate. */
  target: number
  /** Exit after, in minutes; 0 for no time limit. */
  minutes: number
  rampSeconds: number
  thinkMs: number
  /** 0 means 10 times the Arrival Rate. */
  maxVirtualUsers: number
  /** Exit after this many Attacks; 0 for no limit. */
  attacks: number
}

/** A quantile ("q:0.99") or one of the other built-in kinds. */
export type Condition = `q:${number}` | 'failure_ratio' | 'throughput' | 'dropped_ratio' | 'no_warnings'

export interface ThresholdForm {
  key: number
  /** The Stage key it is attached to, or 'all' for the Plan. */
  scope: 'all' | number
  /** '' for all Attackers together. */
  attacker: string
  condition: Condition
  /** Milliseconds, a percentage or Attacks per second, by condition. */
  limit: number
  abort: boolean
}

export interface PlanForm {
  name: string
  stages: StageForm[]
  thresholds: ThresholdForm[]
  /** The custom Thresholds of the program, which cannot be submitted. */
  custom: string[]
  attackTimeoutMs: number
  expectedWorkers: number
}

const NS = { ms: 1e6, s: 1e9, min: 60e9 }

let nextKey = 1
export const newKey = () => nextKey++

/** Rounds away the noise of float arithmetic: 0.1 * 3 → 0.3. */
const tidy = (v: number) => Number(v.toPrecision(12))

export const quantileConditions: Condition[] = ['q:0.5', 'q:0.9', 'q:0.95', 'q:0.99', 'q:0.999']

export const blankStage = (): StageForm => ({ key: newKey(), model: 'closed', target: 10, minutes: 1, rampSeconds: 0, thinkMs: 0, maxVirtualUsers: 0, attacks: 0 })

function stageForm(s: Stage): StageForm {
  const base = { key: newKey(), minutes: tidy(s.Exit.Duration / NS.min), rampSeconds: tidy(s.Load.Ramp / NS.s), attacks: s.Exit.Attacks }
  return s.Load.Model === 'closed'
    ? { ...base, model: 'closed', target: s.Load.Concurrency, thinkMs: tidy(s.Load.ThinkTime / NS.ms), maxVirtualUsers: 0 }
    : { ...base, model: 'open', target: s.Load.ArrivalRate, thinkMs: 0, maxVirtualUsers: s.Load.MaxVirtualUsers }
}

function thresholdForm(t: ThresholdSpec, scope: ThresholdForm['scope']): ThresholdForm {
  const f = { key: newKey(), scope, attacker: t.Attacker, abort: t.AbortOnFail }
  switch (t.Kind) {
    case 'quantile':
      return { ...f, condition: `q:${t.Quantile}`, limit: tidy(t.Duration / NS.ms) }
    case 'failure_ratio':
    case 'dropped_ratio':
      return { ...f, condition: t.Kind, limit: tidy(t.Value * 100) }
    case 'throughput':
      return { ...f, condition: 'throughput', limit: t.Value }
    default:
      return { ...f, condition: 'no_warnings', limit: 0 }
  }
}

/** The form for a Plan; a blank one without. */
export function fromPlan(plan: Plan | null, expectedWorkers: number): PlanForm {
  if (!plan) return { name: 'plan', stages: [blankStage()], thresholds: [], custom: [], attackTimeoutMs: 0, expectedWorkers }
  const stages = (plan.Stages ?? []).map(stageForm)
  const thresholds: ThresholdForm[] = []
  const custom: string[] = []
  const add = (t: ThresholdSpec, scope: ThresholdForm['scope']) => (t.Kind === 'custom' ? custom.push(t.Name) : thresholds.push(thresholdForm(t, scope)))
  for (const t of plan.Thresholds ?? []) add(t, 'all')
  ;(plan.Stages ?? []).forEach((s, i) => (s.Thresholds ?? []).forEach((t) => add(t, stages[i].key)))
  return {
    name: plan.Name,
    stages: stages.length ? stages : [blankStage()],
    thresholds,
    custom,
    attackTimeoutMs: tidy(plan.AttackTimeout / NS.ms),
    expectedWorkers,
  }
}

function thresholdSpec(t: ThresholdForm): ThresholdSpec {
  const spec: ThresholdSpec = { Attacker: t.attacker, Kind: 'no_warnings', Quantile: 0, Duration: 0, Value: 0, Name: '', AbortOnFail: t.abort }
  if (t.condition.startsWith('q:')) return { ...spec, Kind: 'quantile', Quantile: Number(t.condition.slice(2)), Duration: Math.round(t.limit * NS.ms) }
  switch (t.condition) {
    case 'failure_ratio':
      return { ...spec, Kind: 'failure_ratio', Value: tidy(t.limit / 100) }
    case 'dropped_ratio':
      return { ...spec, Attacker: '', Kind: 'dropped_ratio', Value: tidy(t.limit / 100) }
    case 'throughput':
      return { ...spec, Kind: 'throughput', Value: t.limit }
    default:
      return { ...spec, Attacker: '' }
  }
}

/** The Plan the form describes. */
export function toPlan(f: PlanForm): Plan {
  const n = (v: number) => (Number.isFinite(v) ? v : 0)
  return {
    Name: f.name,
    AttackTimeout: Math.round(n(f.attackTimeoutMs) * NS.ms),
    Thresholds: f.thresholds.filter((t) => t.scope === 'all').map(thresholdSpec),
    Stages: f.stages.map((s) => ({
      Load:
        s.model === 'closed'
          ? { Model: 'closed', Concurrency: Math.round(n(s.target)), Ramp: Math.round(n(s.rampSeconds) * NS.s), ThinkTime: Math.round(n(s.thinkMs) * NS.ms) }
          : { Model: 'open', ArrivalRate: n(s.target), Ramp: Math.round(n(s.rampSeconds) * NS.s), MaxVirtualUsers: Math.round(n(s.maxVirtualUsers)) },
      Exit: { Duration: Math.round(n(s.minutes) * NS.min), Attacks: Math.round(n(s.attacks)) },
      Thresholds: f.thresholds.filter((t) => t.scope === s.key).map(thresholdSpec),
    })),
  }
}

/** The unit of a Threshold's limit in the form. */
export const limitUnit = (c: Condition) => (c.startsWith('q:') ? 'ms' : c === 'throughput' ? 'per second' : c === 'no_warnings' ? '' : '%')
