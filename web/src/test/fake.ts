import { act } from '@testing-library/react'
import type { Backend } from '../api/backend'
import type { Defaults, Push, RunState, Submission, Workers } from '../api/types'
import defaults from './fixtures/defaults.json'
import idleRun from './fixtures/idle-run.json'
import workersIdle from './fixtures/workers-idle.json'

/** A Controller that answers with fixed documents and pushes on demand. */
export class FakeBackend implements Backend {
  run: RunState
  workers: Workers
  defaults: Defaults
  submissions: Submission[] = []
  stops = 0
  startError: string | null = null
  stopError: string | null = null
  reportURL = '/api/v1/report'
  private listeners: ((p: Push) => void)[] = []

  constructor(init: { run?: unknown; workers?: unknown; defaults?: unknown } = {}) {
    this.run = structuredClone((init.run ?? idleRun) as RunState)
    this.workers = structuredClone((init.workers ?? workersIdle) as Workers)
    this.defaults = structuredClone((init.defaults ?? defaults) as Defaults)
  }

  getRun = async () => structuredClone(this.run)
  getWorkers = async () => structuredClone(this.workers)
  getDefaults = async () => structuredClone(this.defaults)
  startRun = async (s: Submission) => {
    this.submissions.push(structuredClone(s))
    if (this.startError) throw new Error(this.startError)
    return structuredClone(this.run)
  }
  stopRun = async () => {
    this.stops++
    if (this.stopError) throw new Error(this.stopError)
  }
  subscribe = (onPush: (p: Push) => void) => {
    this.listeners.push(onPush)
    return () => {
      this.listeners = this.listeners.filter((l) => l !== onPush)
    }
  }

  /** Pushes messages to the page, as the event stream would. */
  push(...ps: unknown[]) {
    act(() => {
      for (const p of ps) for (const l of this.listeners) l(structuredClone(p) as Push)
    })
  }
}
