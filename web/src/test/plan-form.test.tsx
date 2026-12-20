import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { FakeBackend } from './fake'
import finishedRun from './fixtures/finished-run.json'
import runningRun from './fixtures/running-run.json'
import { open } from './render'

const field = (name: string) => screen.getByRole('textbox', { name })

async function setNumber(name: string, value: string) {
  const input = field(name)
  await userEvent.clear(input)
  await userEvent.type(input, value)
  await userEvent.tab()
}

describe('plan form', () => {
  it('is what the Run page shows while there is no Run, filled with the Plan defined in the program', async () => {
    open(new FakeBackend())
    expect(await screen.findByRole('heading', { name: 'Plan a run' })).toBeInTheDocument()
    expect(field('Plan name')).toHaveValue('example')
    // One row per Stage: Load Model, target level, length, Ramp.
    expect(screen.getByRole('button', { name: /Stage 1 load model/ })).toHaveTextContent('Fixed number of users')
    expect(field('Stage 1 target')).toHaveValue('50')
    expect(field('Stage 1 length')).toHaveValue('1')
    expect(field('Stage 1 ramp')).toHaveValue('10')
    expect(screen.getByRole('button', { name: /Stage 2 load model/ })).toHaveTextContent('Fixed arrival rate')
    expect(field('Stage 2 target')).toHaveValue('200')
    expect(screen.getByRole('button', { name: 'Start run' })).toBeInTheDocument()
  })

  it('keeps Thresholds and more settings folded, and shows the Mix without letting it be edited', async () => {
    open(new FakeBackend())
    const thresholds = await screen.findByRole('button', { name: /Thresholds, 1 set/ })
    expect(thresholds).toHaveAttribute('aria-expanded', 'false')
    expect(screen.getByRole('button', { name: /More settings/ })).toHaveAttribute('aria-expanded', 'false')
    const mix = screen.getByRole('list', { name: 'Mix' })
    expect(within(mix).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['home×2', 'search×1'])
    expect(within(mix).queryByRole('textbox')).toBeNull()
  })

  it('previews the load curve as the Stages are edited', async () => {
    open(new FakeBackend())
    const curve = await screen.findByRole('img', { name: /Load curve/ })
    expect(curve).toHaveAccessibleName('Load curve, 2 min: stage 1 ramps to 50 users in 10 s and holds until 1 min; stage 2 ramps to 200 per second in 10 s and holds until 2 min.')
    await setNumber('Stage 1 target', '80')
    await setNumber('Stage 2 length', '3')
    expect(curve).toHaveAccessibleName('Load curve, 4 min: stage 1 ramps to 80 users in 10 s and holds until 1 min; stage 2 ramps to 200 per second in 10 s and holds until 4 min.')
    await userEvent.click(screen.getByRole('button', { name: 'Add stage' }))
    expect(curve).toHaveAccessibleName(/stage 3 holds 200 per second until 7 min\.$/)
  })

  it('says the run waits for more workers only when it is asked to wait for them', async () => {
    open(new FakeBackend({ workers: { online: [], left: [] } }))
    await screen.findByRole('heading', { name: 'Plan a run' })
    expect(screen.getByText(/0 workers online/)).not.toHaveTextContent(/waits for/)
    await userEvent.click(screen.getByRole('button', { name: /More settings/ }))
    await setNumber('Workers to wait for', '2')
    expect(screen.getByText(/0 workers online/)).toHaveTextContent('0 workers online; the run waits for 2 more.')
  })

  it('starts a Run of the Plan as edited', async () => {
    const backend = new FakeBackend()
    open(backend)
    await screen.findByRole('heading', { name: 'Plan a run' })
    await userEvent.clear(field('Plan name'))
    await userEvent.type(field('Plan name'), 'peak')
    await setNumber('Stage 1 target', '80')
    await setNumber('Stage 1 ramp', '5')
    await userEvent.click(screen.getByRole('button', { name: /Stage 2 load model/ }))
    await userEvent.click(await screen.findByRole('option', { name: 'Fixed number of users' }))
    await setNumber('Stage 2 target', '120')

    await userEvent.click(screen.getByRole('button', { name: /Thresholds, 1 set/ }))
    await setNumber('Threshold 1 limit', '2')
    await userEvent.click(screen.getByRole('button', { name: 'Add threshold' }))
    await userEvent.click(screen.getByRole('button', { name: /Threshold 2 attacker/ }))
    await userEvent.click(await screen.findByRole('option', { name: 'search' }))
    await setNumber('Threshold 2 limit', '250')
    await userEvent.click(screen.getByRole('switch', { name: 'Threshold 2: stop the run if not met' }))

    await userEvent.click(screen.getByRole('button', { name: /More settings/ }))
    await setNumber('Workers to wait for', '3')
    await setNumber('Stage 1 think time', '250')

    await userEvent.click(screen.getByRole('button', { name: 'Start run' }))
    await waitFor(() => expect(backend.submissions).toHaveLength(1))
    expect(backend.submissions[0]).toEqual({
      expectedWorkers: 3,
      plan: {
        Name: 'peak',
        AttackTimeout: 0,
        Thresholds: [
          { Attacker: '', Kind: 'failure_ratio', Quantile: 0, Duration: 0, Value: 0.02, Name: '', AbortOnFail: false },
          { Attacker: 'search', Kind: 'quantile', Quantile: 0.99, Duration: 250_000_000, Value: 0, Name: '', AbortOnFail: true },
        ],
        Stages: [
          { Load: { Model: 'closed', Concurrency: 80, Ramp: 5e9, ThinkTime: 250_000_000 }, Exit: { Duration: 60e9, Attacks: 0 }, Thresholds: [] },
          { Load: { Model: 'closed', Concurrency: 120, Ramp: 10e9, ThinkTime: 0 }, Exit: { Duration: 60e9, Attacks: 0 }, Thresholds: [] },
        ],
      },
    })
  })

  it('shows why the Controller refused the Plan', async () => {
    const backend = new FakeBackend()
    backend.startError = 'ultron: stage 1: the Ramp (10s) must be shorter than the Stage (10s)'
    open(backend)
    await userEvent.click(await screen.findByRole('button', { name: 'Start run' }))
    expect(await screen.findByText(backend.startError)).toBeInTheDocument()
  })

  it('leaves out the custom Thresholds of the program, saying so', async () => {
    const backend = new FakeBackend()
    backend.defaults.plan!.Thresholds!.push({ Attacker: '', Kind: 'custom', Quantile: 0, Duration: 0, Value: 0, Name: 'cache hit ratio', AbortOnFail: false })
    open(backend)
    await userEvent.click(await screen.findByRole('button', { name: /Thresholds, 1 set/ }))
    expect(screen.getByText(/is written in Go/)).toHaveTextContent('cache hit ratio is written in Go and applies only to runs started from the program.')
    await userEvent.click(screen.getByRole('button', { name: 'Start run' }))
    await waitFor(() => expect(backend.submissions).toHaveLength(1))
    expect(backend.submissions[0].plan.Thresholds!.map((t) => t.Kind)).toEqual(['failure_ratio'])
  })

  it('comes back with Plan another run once a Run finished', async () => {
    const backend = new FakeBackend({ run: finishedRun })
    open(backend)
    await userEvent.click(await screen.findByRole('button', { name: 'Plan another run' }))
    expect(await screen.findByRole('heading', { name: 'Plan a run' })).toBeInTheDocument()
    expect(field('Plan name')).toHaveValue('example')
  })

  it('keeps the edits through a visit to the Workers page', async () => {
    open(new FakeBackend())
    await screen.findByRole('heading', { name: 'Plan a run' })
    await setNumber('Stage 1 target', '80')
    await userEvent.click(screen.getByRole('tab', { name: /Workers/ }))
    await screen.findByRole('heading', { name: 'Workers' })
    await userEvent.click(screen.getByRole('tab', { name: /Run/ }))
    expect(await screen.findByRole('heading', { name: 'Plan a run' })).toBeInTheDocument()
    expect(field('Stage 1 target')).toHaveValue('80')
  })

  it('stays on Plan another run, with its edits, through a visit to the Workers page', async () => {
    open(new FakeBackend({ run: finishedRun }))
    await userEvent.click(await screen.findByRole('button', { name: 'Plan another run' }))
    await screen.findByRole('heading', { name: 'Plan a run' })
    await setNumber('Stage 1 target', '80')
    await userEvent.click(screen.getByRole('tab', { name: /Workers/ }))
    await screen.findByRole('heading', { name: 'Workers' })
    await userEvent.click(screen.getByRole('tab', { name: /Run/ }))
    expect(await screen.findByRole('heading', { name: 'Plan a run' })).toBeInTheDocument()
    expect(field('Stage 1 target')).toHaveValue('80')
  })

  it('gives way to the Run page when a Run starts', async () => {
    const backend = new FakeBackend()
    open(backend)
    await screen.findByRole('heading', { name: 'Plan a run' })
    backend.push({ name: 'state', data: runningRun })
    expect(screen.queryByRole('heading', { name: 'Plan a run' })).toBeNull()
    expect(screen.getByRole('button', { name: 'Stop run' })).toBeInTheDocument()
  })
})
