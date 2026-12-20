// The load curve: a Plan drawn as its target load over time. Each Load
// Model is scaled to its own largest target, since users and Attacks per
// second do not share a scale; a Stage that changes model starts from zero,
// as the Controller does.

import { count, level, span } from './format'

export interface CurveStage {
  model: 'closed' | 'open'
  target: number
  /** Ramp, in ns. */
  ramp: number
  /** Planned Exit Condition: a duration in ns and a number of Attacks, 0 for none. */
  duration: number
  attacks: number
  /** How long it is drawn, in ns: its duration, how long it ran, or a stand-in. */
  length: number
  /** planned: not started; active: running; done: over. */
  status: 'planned' | 'active' | 'done'
}

export interface CurvePart {
  stage: number
  phase: 'ramp' | 'steady'
  /** ns from the start. */
  x0: number
  x1: number
  /** Levels scaled to 0..1. */
  from: number
  to: number
}

export interface Curve {
  parts: CurvePart[]
  /** ns from the start where each Stage ends. */
  ends: number[]
  total: number
}

/** How long a Stage that has no duration is drawn. */
export const standInLength = (ramp: number) => Math.max(2 * ramp, 60e9)

/** The level a Stage starts from: the previous one's target under the same model, else 0. */
function startLevel(stages: CurveStage[], i: number): number {
  const prev = stages[i - 1]
  return prev && prev.model === stages[i].model ? prev.target : 0
}

export function layout(stages: CurveStage[]): Curve {
  const max = { closed: 0, open: 0 }
  for (const s of stages) max[s.model] = Math.max(max[s.model], s.target)
  const scale = (s: CurveStage, v: number) => (max[s.model] > 0 ? v / max[s.model] : 0)
  const parts: CurvePart[] = []
  const ends: number[] = []
  let x = 0
  stages.forEach((s, i) => {
    const from = scale(s, startLevel(stages, i))
    const to = scale(s, s.target)
    const ramp = Math.min(s.ramp, s.length)
    if (ramp > 0) parts.push({ stage: i, phase: 'ramp', x0: x, x1: x + ramp, from, to })
    if (s.length > ramp) parts.push({ stage: i, phase: 'steady', x0: x + ramp, x1: x + s.length, from: to, to })
    x += s.length
    ends.push(x)
  })
  return { parts, ends, total: x }
}

/** What ends a Stage, in words: "1 min", "1,000 attacks", "stopped". */
function until(s: CurveStage, end: number): string {
  const time = s.duration > 0 ? span(end) : ''
  const attacks = s.attacks > 0 ? `${count(s.attacks)} attacks` : ''
  if (time && attacks) return `${time} or ${attacks}`
  return time || attacks || 'stopped'
}

/** The curve in words, for those who do not see it. */
export function describe(stages: CurveStage[]): string {
  const { ends, total } = layout(stages)
  const bounded = stages.every((s) => s.duration > 0)
  const phrases = stages.map((s, i) => {
    const what = level(s.model, s.target)
    const end = until(s, ends[i])
    if (s.ramp > 0 && startLevel(stages, i) !== s.target) return `stage ${i + 1} ramps to ${what} in ${span(s.ramp)} and holds until ${end}`
    return `stage ${i + 1} holds ${what} until ${end}`
  })
  return `Load curve${bounded ? `, ${span(total)}` : ''}: ${phrases.join('; ')}.`
}
