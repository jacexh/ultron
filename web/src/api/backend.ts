import type { Defaults, Push, RunState, Submission, Workers } from './types'

/** The Controller's REST interface, as the app uses it. Tests pass a fake. */
export interface Backend {
  getRun(): Promise<RunState>
  getWorkers(): Promise<Workers>
  getDefaults(): Promise<Defaults>
  /** Submits a Plan; rejects with an Error whose message is the server's. */
  startRun(s: Submission): Promise<RunState>
  stopRun(): Promise<void>
  /** Follows the event stream; returns the function that stops following. */
  subscribe(onPush: (p: Push) => void, onConnection: (connected: boolean) => void): () => void
  /** Where the Report is downloaded from. */
  reportURL: string
}

const pushNames = ['state', 'timepoint', 'event', 'segment', 'workers'] as const

async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(path, {
    method,
    headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  const text = await res.text()
  // A proxy in front of the Controller answers its own errors in HTML: the
  // status says what happened, the body does not.
  let doc: { error?: string } | null = null
  try {
    doc = text ? JSON.parse(text) : null
  } catch (err) {
    if (res.ok) throw err
  }
  if (!res.ok) throw new Error(doc?.error ?? `${method} ${path}: ${res.status} ${res.statusText}`)
  return doc as T
}

/** The Backend of the Controller that serves the page. */
export function httpBackend(base = '/api/v1'): Backend {
  return {
    getRun: () => call('GET', `${base}/run`),
    getWorkers: () => call('GET', `${base}/workers`),
    getDefaults: () => call('GET', `${base}/defaults`),
    startRun: (s) => call('POST', `${base}/run`, s),
    stopRun: async () => {
      await call('POST', `${base}/run/stop`)
    },
    subscribe(onPush, onConnection) {
      const es = new EventSource(`${base}/events`)
      es.onopen = () => onConnection(true)
      es.onerror = () => onConnection(false)
      for (const name of pushNames) {
        es.addEventListener(name, (e) => onPush({ name, data: JSON.parse((e as MessageEvent<string>).data) } as Push))
      }
      return () => es.close()
    },
    reportURL: `${base}/report`,
  }
}
