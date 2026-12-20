import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { FakeBackend } from './fake'
import runningRun from './fixtures/running-run.json'
import workersRunning from './fixtures/workers-running.json'
import { open } from './render'

const worker = (over: object) => ({ ...workersRunning.online[0], ...over })

describe('Workers page', () => {
  it('lists the online Workers with Virtual Users, Start Lag and status', async () => {
    const backend = new FakeBackend({
      workers: { online: [worker({ Index: 0, Name: 'gen-01', VirtualUsers: 25, StartLag: 3_400_000 }), worker({ Index: 1, Name: 'gen-02', VirtualUsers: 25, StartLag: 132_000_000 })], left: [] },
    })
    open(backend, '/workers')
    const table = await screen.findByRole('grid', { name: 'Online workers' })
    const rows = within(table).getAllByRole('row').slice(1)
    expect(rows.map((r) => [...r.querySelectorAll('[role=rowheader],[role=gridcell]')].map((c) => c.textContent))).toEqual([
      ['gen-01', '25', '3.4', 'Running'],
      ['gen-02', '25', '132', 'Running'],
    ])
  })

  it('marks the Worker a Start Lag warning is about, whatever its name', async () => {
    const lagging = { Index: 1, Name: 'gen-02', Version: 'v3.0.0', JoinTime: '2026-12-20T08:30:00Z', LeaveTime: '0001-01-01T00:00:00Z', VirtualUsers: 25, StartLag: 132_000_000 }
    const run = structuredClone(runningRun)
    // The message as the Controller words it: the index, then the name.
    run.report.Events = [{ Kind: 'warning', Time: '2026-12-20T08:33:30Z', Message: 'worker 1 (gen-02): Start Lag reached 132ms, over 100ms: the load generator may have become the bottleneck', Segment: null, Worker: lagging }] as never
    const backend = new FakeBackend({
      run,
      workers: { online: [worker({ Index: 0, Name: 'gen-01', Status: 'running' }), worker({ Index: 1, Name: 'gen-02', Status: 'running' })], left: [] },
    })
    open(backend, '/workers')
    const table = await screen.findByRole('grid', { name: 'Online workers' })
    const rows = within(table).getAllByRole('row').slice(1)
    expect(rows.map((r) => r.querySelector('[role=gridcell]:last-child')?.textContent)).toEqual(['Running', 'Cannot keep up'])
  })

  it('shows the online count on the page tab, following pushes', async () => {
    const backend = new FakeBackend()
    open(backend)
    expect(await screen.findByRole('tab', { name: /Workers\s*1/ })).toBeInTheDocument()
    backend.push({ name: 'workers', data: { online: [worker({ Index: 0 }), worker({ Index: 1, Name: 'gen-02' })], left: [] } })
    expect(screen.getByRole('tab', { name: /Workers\s*2/ })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('tab', { name: /Workers/ }))
    expect(await screen.findByRole('heading', { name: 'Workers' })).toBeInTheDocument()
    expect(location.pathname).toBe('/workers')
  })

  it('accounts in one sentence for the Workers that left the Run', async () => {
    const left = worker({ Index: 2, Name: 'gen-03', Status: 'left', VirtualUsers: 0, StartLag: 0, LeaveTime: '2026-12-20T14:09:40Z', LeaveReason: 'disconnected' })
    const backend = new FakeBackend({ workers: { online: [worker({})], left: [left] } })
    open(backend, '/workers')
    expect(await screen.findByText(/gen-03 left the run at 14:09:40 \(disconnected\)\./)).toBeInTheDocument()
  })

  it('says so when no Worker is online', async () => {
    open(new FakeBackend({ workers: { online: [], left: [] } }), '/workers')
    expect(await screen.findByText(/No workers are online/)).toBeInTheDocument()
  })
})
