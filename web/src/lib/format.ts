// How numbers read on the page. Durations arrive in nanoseconds.

const NS_PER_MS = 1e6
const NS_PER_S = 1e9

/** A count with thousands separators: 41,200. */
export const count = (n: number) => Math.round(n).toLocaleString('en-US')

/** Milliseconds without the unit: 0.42, 3.4, 132, 1,288. */
export function ms(ns: number): string {
  const v = ns / NS_PER_MS
  if (v === 0) return '0'
  if (v < 1) return v.toFixed(2)
  if (v < 10) return v.toFixed(1)
  return count(v)
}

/** A Response Time with its unit: 850 ms, 1 s, 1.29 s. */
export function responseTime(ns: number): string {
  if (ns >= NS_PER_S) return `${Number((ns / NS_PER_S).toFixed(2))} s`
  return `${ms(ns)} ms`
}

/** A ratio as a percentage: 0.20%. */
export function percent(r: number): string {
  const v = r * 100
  if (v !== 0 && v < 0.01) return '<0.01%'
  return `${v.toFixed(2)}%`
}

/** A rate per second: 137/s, 0.5/s. */
export function rate(r: number): string {
  if (r < 10) return `${Number(r.toFixed(1)).toLocaleString('en-US')}/s`
  return `${count(r)}/s`
}

/** A span of time: 45 s, 5 min, 1 min 30 s, 1 h 5 min. */
export function span(ns: number): string {
  const s = Math.max(0, Math.floor(ns / NS_PER_S))
  if (s < 60) return `${s} s`
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const rest = s % 60
  if (h > 0) return m ? `${h} h ${m} min` : `${h} h`
  return rest ? `${m} min ${rest} s` : `${m} min`
}

/** Elapsed time on a chart axis: 0:45, 12:05, 1:02:03. */
export function clockSpan(ns: number): string {
  const s = Math.max(0, Math.round(ns / NS_PER_S))
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const ss = String(s % 60).padStart(2, '0')
  return h ? `${h}:${String(m).padStart(2, '0')}:${ss}` : `${m}:${ss}`
}

/** The time of day, local: 14:09:40. */
export function timeOfDay(iso: string): string {
  return new Date(iso).toLocaleTimeString('en-GB', { hour12: false })
}

/** Whether a time from the server is set (not the zero time). */
export const isSet = (iso: string | undefined | null): iso is string => !!iso && !iso.startsWith('0001-')

/** The load level of a model: "50 users", "200 per second". */
export function level(model: 'closed' | 'open', v: number): string {
  return model === 'closed' ? `${count(v)} ${v === 1 ? 'user' : 'users'}` : `${Number(v.toFixed(2)).toLocaleString('en-US')} per second`
}

/** "p99" for 0.99, "p99.9" for 0.999. */
export const quantileName = (q: number) => `p${Number((q * 100).toFixed(4))}`

/** Joins names in a sentence: "a", "a and b", "a, b and c". */
export function list(items: string[]): string {
  if (items.length < 2) return items.join('')
  return `${items.slice(0, -1).join(', ')} and ${items[items.length - 1]}`
}

/** Starts a message as a sentence: "worker local joined" → "Worker local joined". */
export const sentence = (s: string) => s.charAt(0).toUpperCase() + s.slice(1)
