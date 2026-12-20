import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { FakeBackend } from './fake'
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
