import { Chip, Typography } from '@heroui/react'
import type { ReactNode } from 'react'
import { Area, AreaChart, CartesianGrid, Line, LineChart, ReferenceLine, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts'
import type { ThresholdResult } from '../api/types'
import { clockSpan, ms as msText, percent, rate, sentence } from '../lib/format'
import { observedText, thresholdText, type ChartPoint, type StageView } from '../lib/run'
import { Pick } from './fields'

export function VerdictChip({ verdict }: { verdict: ThresholdResult['Verdict'] }) {
  if (verdict === 'passed')
    return (
      <Chip color="success" size="sm" variant="soft">
        Met
      </Chip>
    )
  if (verdict === 'failed')
    return (
      <Chip color="danger" size="sm" variant="soft">
        Not met
      </Chip>
    )
  return (
    <Chip size="sm" variant="soft">
      Not judged yet
    </Chip>
  )
}

/** The verdicts of some Thresholds, one per line. */
export function Verdicts({ results }: { results: ThresholdResult[] }) {
  if (!results.length) return null
  return (
    <ul className="flex flex-col gap-1.5">
      {results.map((r, i) => (
        <li key={i} className="flex flex-wrap items-center gap-2 text-sm">
          <VerdictChip verdict={r.Verdict} />
          <span>
            {r.Spec.Attacker ? thresholdText(r.Spec) : sentence(thresholdText(r.Spec))}
            {observedText(r) && <span className="num text-muted">, was {observedText(r)}</span>}
          </span>
        </li>
      ))}
    </ul>
  )
}

interface Limit {
  y: number
  text: string
}

interface ChartProps {
  data: ChartPoint[]
  value: (p: ChartPoint) => number | undefined
  domain: [number, number]
  format: (v: number) => string
  limits: Limit[]
  area?: boolean
  danger?: boolean
  showX?: boolean
}

const tick = { fontSize: 11, fill: 'var(--muted)' }

/** Ticks on whole, round seconds across the domain (ns), five or so. */
function timeTicks([from, to]: [number, number]): number[] {
  const s = 1e9
  const step = [1, 2, 5, 10, 15, 30, 60, 120, 300, 600, 900, 1800, 3600].find((n) => (to - from) / (n * s) <= 6) ?? 7200
  const ticks: number[] = []
  for (let t = Math.ceil(from / (step * s)) * step * s; t <= to; t += step * s) ticks.push(t)
  return ticks
}

function Chart({ data, value, domain, format, limits, area, danger, showX }: ChartProps) {
  const color = danger ? 'var(--danger)' : 'var(--accent)'
  const rows = data.map((p) => ({ t: p.t, v: value(p) }))
  const C = area ? AreaChart : LineChart
  return (
    <ResponsiveContainer height={showX ? 148 : 124} width="100%">
      <C data={rows} margin={{ top: 8, right: 8, left: 0, bottom: 0 }} syncId="stage" syncMethod="value">
        <CartesianGrid stroke="var(--separator)" vertical={false} />
        <XAxis allowDataOverflow axisLine={false} dataKey="t" domain={domain} hide={!showX} tick={tick} tickFormatter={clockSpan} tickLine={false} ticks={timeTicks(domain)} type="number" />
        <YAxis axisLine={false} tick={tick} tickFormatter={format} tickLine={false} width={56} />
        <Tooltip
          contentStyle={{ background: 'var(--overlay)', color: 'var(--overlay-foreground)', border: '1px solid var(--border)', borderRadius: 12, fontSize: 12 }}
          cursor={{ stroke: 'var(--foreground)', strokeWidth: 1 }}
          formatter={(v) => [format(Number(v)), '']}
          labelFormatter={(t) => clockSpan(Number(t))}
          separator=""
        />
        {limits.map((l, i) => (
          <ReferenceLine key={i} ifOverflow="extendDomain" label={{ value: l.text, position: 'insideTopLeft', fontSize: 11, fill: 'var(--danger)' }} stroke="var(--danger)" strokeDasharray="4 4" y={l.y} />
        ))}
        {area ? (
          <Area dataKey="v" fill={color} fillOpacity={0.12} isAnimationActive={false} stroke={color} strokeWidth={1.75} />
        ) : (
          <Line connectNulls dataKey="v" dot={false} isAnimationActive={false} stroke={color} strokeWidth={1.75} />
        )}
      </C>
    </ResponsiveContainer>
  )
}

function Metric({ title, now, unit, label, results, children }: { title: ReactNode; now: string; unit: string; label: string; results: ThresholdResult[]; children: ReactNode }) {
  return (
    <section aria-label={label} className="grid items-center gap-x-6 gap-y-3 border-b border-separator py-4 last:border-b-0 lg:grid-cols-metric">
      <div className="flex flex-col gap-2">
        <div className="text-sm text-muted">{title}</div>
        <div className="num text-3xl font-semibold leading-none">
          {now}
          <span className="ms-1 text-sm font-normal text-muted">{unit}</span>
        </div>
        <Verdicts results={results} />
      </div>
      <div className="min-w-0">{children}</div>
    </section>
  )
}

interface Props {
  view: StageView
  /** The Attacker whose p99 is drawn. */
  attacker: string
  setAttacker: (a: string) => void
}

const isP99 = (r: ThresholdResult) => r.Spec.Kind === 'quantile' && Math.abs(r.Spec.Quantile - 0.99) < 1e-9

/** The three trends of a Stage's steady part, on one time axis, with the Thresholds' limits. */
export function Trends({ view, attacker, setAttacker }: Props) {
  const { points, thresholds } = view
  const domain: [number, number] = points.length ? [points[0].t, points[points.length - 1].t] : [0, 1]
  const throughputs = thresholds.filter((r) => r.Spec.Kind === 'throughput' && !r.Spec.Attacker)
  const p99s = thresholds.filter((r) => isP99(r) && r.Spec.Attacker === attacker)
  const failures = thresholds.filter((r) => r.Spec.Kind === 'failure_ratio' && !r.Spec.Attacker)
  const others = thresholds.filter((r) => !throughputs.includes(r) && !p99s.includes(r) && !failures.includes(r))
  const p99 = view.p99[attacker]
  // A trend turns red when its Threshold is not met: by the verdict once
  // the segment is final, by the figure so far before.
  const missed = (rs: ThresholdResult[], now: (r: ThresholdResult) => boolean) => rs.some((r) => (view.final ? r.Verdict === 'failed' : now(r)))
  return (
    <div className="flex flex-col gap-4">
      <div className="border-y border-separator">
        <Metric label="Throughput" now={view.throughput === undefined ? '–' : rate(view.throughput).replace('/s', '')} results={throughputs} title="Throughput" unit="per second">
          <Chart
            area
            danger={missed(throughputs, (r) => view.throughput !== undefined && view.throughput < r.Spec.Value)}
            data={points}
            domain={domain}
            format={(v) => rate(v).replace('/s', '')}
            limits={throughputs.map((r) => ({ y: r.Spec.Value, text: `at least ${rate(r.Spec.Value)}` }))}
            value={(p) => p.throughput}
          />
        </Metric>
        <Metric
          label="p99"
          now={p99 === undefined ? '–' : msText(p99)}
          results={p99s}
          title={
            <div className="flex items-center gap-2">
              <span>p99 of</span>
              <div className="w-40">
                <Pick ariaLabel="Attacker of the p99 trend" options={view.attackers.map((a): [string, string] => [a, a])} value={attacker} onChange={setAttacker} />
              </div>
            </div>
          }
          unit="ms"
        >
          <Chart
            danger={missed(p99s, (r) => p99 !== undefined && p99 > r.Spec.Duration)}
            data={points}
            domain={domain}
            format={(v) => msText(v * 1e6)} limits={p99s.map((r) => ({ y: r.Spec.Duration / 1e6, text: `at most ${msText(r.Spec.Duration)} ms` }))} value={(p) => p.p99[attacker]} />
        </Metric>
        <Metric label="Failure ratio" now={view.failureRatio === undefined ? '–' : percent(view.failureRatio).replace('%', '')} results={failures} title={view.final ? 'Failure ratio' : 'Failure ratio so far'} unit="%">
          <Chart
            danger={missed(failures, (r) => view.failureRatio !== undefined && view.failureRatio > r.Spec.Value)}
            data={points}
            domain={domain}
            format={(v) => `${Number(v.toFixed(2))}`}
            limits={failures.map((r) => ({ y: r.Spec.Value * 100, text: `at most ${Number((r.Spec.Value * 100).toFixed(3))}%` }))}
            showX
            value={(p) => p.failure}
          />
        </Metric>
      </div>
      {others.length > 0 && (
        <div className="flex flex-col gap-2">
          <Typography color="muted" type="body-sm">
            Other thresholds
          </Typography>
          <Verdicts results={others} />
        </div>
      )}
    </div>
  )
}
