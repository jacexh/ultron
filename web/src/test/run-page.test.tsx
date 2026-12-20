import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import type { Push, RunState } from '../api/types'
import { FakeBackend } from './fake'
import finishedRun from './fixtures/finished-run.json'
import runningRun from './fixtures/running-run.json'
import stream from './fixtures/stream.json'
import { open } from './render'

const heading = () => screen.getAllByRole('heading', { level: 2 })[0]

/** The cells of the statistics table, row by row. */
function figures(): string[][] {
  const table = screen.getByRole('grid', { name: /Figures of stage/ })
  return within(table)
    .getAllByRole('row')
    .slice(1)
    .map((r) => [...r.querySelectorAll('[role=rowheader],[role=gridcell]')].map((c) => c.textContent ?? ''))
}

function columns(): string[] {
  const table = screen.getByRole('grid', { name: /Figures of stage/ })
  return within(table)
    .getAllByRole('columnheader')
    .map((c) => c.textContent ?? '')
}

/** The verdict shown for a Threshold. */
const verdict = (threshold: string) => screen.getAllByRole('listitem').find((li) => li.textContent?.includes(threshold))?.textContent

const finished = (patch: (r: RunState) => void) => {
  const run = structuredClone(finishedRun) as RunState
  patch(run)
  return run
}

describe('Run page, running', () => {
  it('says how the Run is doing in its title, with the Plan and progress beneath, and offers to stop it', async () => {
    const backend = new FakeBackend({ run: runningRun })
    open(backend)
    await screen.findByRole('button', { name: 'Stop run' })
    expect(heading()).toHaveTextContent('Failing: search p99 was over its limit in stage 1')
    expect(screen.getByText('checkout-peak, 33 s of 50 s, stage 2 of 2.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Stop run' }))
    expect(backend.stops).toBe(1)
  })

  it('shows why the Controller refused to stop the Run', async () => {
    const backend = new FakeBackend({ run: runningRun })
    backend.stopError = 'ultron: no Run is in progress'
    open(backend)
    await userEvent.click(await screen.findByRole('button', { name: 'Stop run' }))
    expect(await screen.findByText(backend.stopError)).toBeInTheDocument()
    expect(screen.getByText('The run did not stop')).toBeInTheDocument()
  })

  it('draws the load curve with every Stage and the current time, and shows the current Stage', async () => {
    open(new FakeBackend({ run: runningRun }))
    const curve = await screen.findByRole('img', { name: /Load curve/ })
    expect(curve).toHaveAccessibleName('Load curve, 50 s: stage 1 ramps to 20 users in 5 s and holds until 25 s; stage 2 ramps to 100 per second in 5 s and holds until 50 s.')
    expect(screen.getByRole('tab', { name: 'Stage 2', selected: true })).toBeInTheDocument()
  })

  it('tabulates the steady part of the Stage so far, one row per Attacker, the extra columns on demand', async () => {
    open(new FakeBackend({ run: runningRun }))
    await screen.findByRole('button', { name: 'Stop run' })
    expect(columns()).toEqual(['Attacker', 'Attacks', 'Failure ratio', 'p50, ms', 'p99, ms'])
    // Only the time points wholly in the steady part count: the one cut at
    // 16:33:27.5685 began 0.8 ms before it, in the Ramp, and is left out.
    expect(figures()).toEqual([
      ['home', '133', '0.00%', '15', '25'],
      ['search', '64', '1.56%', '50', '115'],
    ])
    await userEvent.click(screen.getByRole('switch', { name: 'Show all columns' }))
    expect(columns()).toEqual(['Attacker', 'Attacks', 'Failure ratio', 'Throughput', 'p50, ms', 'p95, ms', 'p99, ms', 'Max, ms'])
    expect(figures().map((r) => [r[0], r[3], r[7]])).toEqual([
      ['home', '67/s', '26'],
      ['search', '32/s', '139'],
    ])
  })

  it('shows the three trends of the selected Stage with the verdicts of its Thresholds', async () => {
    open(new FakeBackend({ run: runningRun }))
    await screen.findByRole('button', { name: 'Stop run' })
    for (const name of ['Throughput', 'p99', 'Failure ratio']) expect(screen.getByRole('region', { name })).toBeInTheDocument()
    expect(verdict('search p99 at most 60 ms')).toMatch(/^Not judged yet/)
    await userEvent.click(screen.getByRole('tab', { name: 'Stage 1' }))
    expect(verdict('search p99 at most 60 ms')).toBe('Not metsearch p99 at most 60 ms, was 149ms')
    expect(verdict('Failure ratio at most 1%')).toBe('MetFailure ratio at most 1%, was 0.89%')
  })

  it('follows what is pushed: time points, finalized segments, the end', async () => {
    const backend = new FakeBackend()
    open(backend)
    await screen.findByRole('heading', { name: 'Plan a run' })
    const pushes = stream as Push[]
    const at = (name: string, f: (p: Push) => boolean) => pushes.findIndex((p) => p.name === name && f(p))
    const stageTwo = at('state', (p) => p.name === 'state' && p.data.report?.Stages?.[1].StartTime.startsWith('0001') === false)
    const stageOneFinal = at('segment', (p) => p.name === 'segment' && p.data.Segment.Stage === 0 && p.data.Segment.Phase === 'steady')

    // Stage 1 holds: its figures so far come from the time points.
    backend.push(...pushes.slice(0, stageTwo))
    expect(heading()).toHaveTextContent('Failing: search p99 is over its limit')
    expect(screen.getByRole('tab', { name: 'Stage 1', selected: true })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Stop run' })).toBeInTheDocument()

    // Stage 2 starts, then Stage 1's steady part is final and judged.
    backend.push(...pushes.slice(stageTwo, stageOneFinal + 1))
    expect(heading()).toHaveTextContent('Failing: search p99 was over its limit in stage 1')
    expect(screen.getByRole('tab', { name: 'Stage 2', selected: true })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('tab', { name: 'Stage 1' }))
    expect(figures().map((r) => r.slice(0, 2))).toEqual([
      ['home', '3,461'],
      ['search', '1,730'],
    ])

    backend.push(...pushes.slice(stageOneFinal + 1))
    expect(heading()).toHaveTextContent('Failed: search p99 was over its limit in stages 1 and 2')
    expect(screen.getByRole('button', { name: 'Plan another run' })).toBeInTheDocument()
  })

  it('raises what makes the figures less trustworthy, with a way to the Workers page', async () => {
    const backend = new FakeBackend({ run: runningRun })
    open(backend)
    await screen.findByRole('button', { name: 'Stop run' })
    expect(screen.queryByRole('alert')).toBeNull()
    backend.push({
      name: 'event',
      data: { Kind: 'warning', Time: '2026-12-20T08:33:30Z', Message: 'worker local: Start Lag reached 132ms, over 100ms: the load generator may have become the bottleneck', Segment: null, Worker: null },
    })
    const alert = screen.getByRole('alert')
    expect(alert).toHaveTextContent('Worker local: Start Lag reached 132ms, over 100ms: the load generator may have become the bottleneck')
    await userEvent.click(within(alert).getByRole('button', { name: 'Show workers' }))
    expect(await screen.findByRole('heading', { name: 'Workers' })).toBeInTheDocument()
  })

  it('keeps the Run log folded at the bottom', async () => {
    const run = structuredClone(runningRun) as RunState
    run.report!.Events = [{ Kind: 'worker joined', Time: '2026-12-20T08:32:56Z', Message: 'worker local joined', Segment: null, Worker: null }]
    open(new FakeBackend({ run }))
    const log = await screen.findByRole('button', { name: /Run log, 1 entry/ })
    expect(log).toHaveAttribute('aria-expanded', 'false')
    await userEvent.click(log)
    expect(within(screen.getByRole('grid', { name: 'Run log' })).getByText('Worker local joined')).toBeInTheDocument()
  })
})

describe('Run page, finished', () => {
  it('is the same page with final figures, offering to plan another run and to download the Report', async () => {
    open(new FakeBackend({ run: finishedRun }))
    await screen.findByRole('button', { name: 'Plan another run' })
    expect(screen.queryByRole('button', { name: 'Stop run' })).toBeNull()
    expect(screen.getByRole('link', { name: 'Download report' })).toHaveAttribute('href', '/api/v1/report')
    expect(heading()).toHaveTextContent('Failed: search p99 was over its limit in stages 1 and 2')
    expect(screen.getByText(/^checkout-peak, ran 50 s, ended \d\d:33:46\.$/)).toBeInTheDocument()
    // The Stage the verdict is about; its steady part only, Ramp left out.
    expect(screen.getByRole('tab', { name: 'Stage 1', selected: true })).toBeInTheDocument()
    expect(figures()).toEqual([
      ['home', '3,461', '0.00%', '15', '25'],
      ['search', '1,730', '2.66%', '41', '149'],
    ])
    await userEvent.click(screen.getByRole('tab', { name: 'Stage 2' }))
    expect(figures().map((r) => r.slice(0, 2))).toEqual([
      ['home', '1,334'],
      ['search', '667'],
    ])
    expect(verdict('Throughput at least 90/s')).toBe('MetThroughput at least 90/s, was 100.045/s')
  })

  it('says it passed when every Threshold was met', async () => {
    const run = finished((r) => {
      r.report!.Verdict = 'passed'
      for (const s of r.report!.Stages!) for (const t of s.Thresholds!) t.Verdict = 'passed'
    })
    open(new FakeBackend({ run }))
    await waitFor(() => expect(heading()).toHaveTextContent('Passed: every threshold was met'))
  })

  it('says it failed because it was stopped', async () => {
    const run = finished((r) => {
      r.report!.EndReason = 'aborted'
      for (const s of r.report!.Stages!) for (const t of s.Thresholds!) t.Verdict = t.Verdict === 'failed' ? 'undecided' : t.Verdict
    })
    open(new FakeBackend({ run }))
    await waitFor(() => expect(heading()).toHaveTextContent('Failed: the run was stopped before it completed'))
  })
})
