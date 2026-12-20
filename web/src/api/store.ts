import type { Push, Report, RunState, SegmentFinalized, Workers } from './types'

/** What the page knows of the Controller: the latest state and the Workers. */
export interface Model {
  run: RunState | null
  workers: Workers | null
  /** The server's clock as of the latest push that carried it, in ms. */
  serverTime: number
  /** The local clock when serverTime was received, in ms. */
  receivedAt: number
  /** Whether the stream delivered a state: a fetched one is older then. */
  streamed: boolean
}

export const emptyModel: Model = { run: null, workers: null, serverTime: 0, receivedAt: 0, streamed: false }

export type Action =
  | { type: 'fetched'; run: RunState }
  | { type: 'fetchedWorkers'; workers: Workers }
  | { type: 'started'; run: RunState }
  | { type: 'push'; push: Push }

const clock = (m: Model, iso: string): Model => ({ ...m, serverTime: Date.parse(iso), receivedAt: Date.now() })

/** Applies what was fetched or pushed. */
export function reduce(m: Model, a: Action): Model {
  switch (a.type) {
    case 'fetched':
      // The stream's first message is a state as of the subscription: once
      // it came, a fetched state may be the older one.
      return m.streamed ? m : clock({ ...m, run: a.run }, a.run.time)
    case 'started':
      // The stream may have told already, and more since.
      if (m.run?.state === 'running') return m
      return clock({ ...m, run: a.run }, a.run.time)
    case 'fetchedWorkers':
      return m.streamed ? m : { ...m, workers: a.workers }
    case 'push':
      return applyPush(m, a.push)
  }
}

function applyPush(m: Model, p: Push): Model {
  switch (p.name) {
    case 'state':
      return clock({ ...m, run: p.data, streamed: true }, p.data.time)
    case 'workers':
      return { ...m, workers: p.data, streamed: true }
    case 'timepoint':
      return clock(withReport(m, (r) => ({ ...r, TimeSeries: [...(r.TimeSeries ?? []), p.data] })), p.data.Time)
    case 'event':
      return withReport(m, (r) => ({ ...r, Events: [...(r.Events ?? []), p.data] }))
    case 'segment':
      return withReport(m, (r) => withSegment(r, p.data))
  }
}

function withReport(m: Model, f: (r: Report) => Report): Model {
  if (!m.run?.report) return m
  return { ...m, run: { ...m.run, report: f(m.run.report) } }
}

function withSegment(r: Report, s: SegmentFinalized): Report {
  const stages = (r.Stages ?? []).map((st, i) => {
    if (i !== s.Segment.Stage) return st
    const seg = s.Segment.Phase === 'ramp' ? { Ramp: s.Segment } : { Steady: s.Segment }
    return { ...st, ...seg, Thresholds: s.Thresholds ?? st.Thresholds }
  })
  return { ...r, Stages: stages }
}
