import { Tabs } from '@heroui/react'
import { type CurveStage, describe, layout } from '../lib/curve'
import { level, span } from '../lib/format'

interface Props {
  stages: CurveStage[]
  /** The Stage shown below, highlighted. */
  selected?: number
  onSelect?: (i: number) => void
  /** ns from the start: where "now" is drawn. */
  now?: number
  /** A plan being edited: every Stage is drawn as planned load. */
  preview?: boolean
  height?: number
}

const W = 1000
const H = 100

/** The Plan as its target load over time; on the Run page it is also the way to move between Stages. */
export function LoadCurve({ stages, selected, onSelect, now, preview, height = 168 }: Props) {
  const { parts, ends, total } = layout(stages)
  const t = total || 1
  const x = (ns: number) => (ns / t) * W
  const y = (v: number) => H - v * (H - 26)
  const pct = (ns: number) => `${(ns / t) * 100}%`
  const fill = (i: number) => {
    if (i === selected) return 'var(--accent)'
    if (preview || stages[i].status !== 'planned') return 'var(--accent-soft)'
    return 'var(--default)'
  }
  const solid = (i: number) => preview || stages[i].status !== 'planned'
  const labels = stages.map((s, i) => {
    const p = parts.filter((q) => q.stage === i)
    const last = p[p.length - 1]
    return last && { i, x0: p.find((q) => q.phase === 'steady')?.x0 ?? last.x0, x1: last.x1, top: y(last.to), text: level(s.model, s.target) }
  })
  return (
    <div>
      <div aria-label={describe(stages)} className="relative" role="img" style={{ height }}>
        <svg aria-hidden className="absolute inset-0 h-full w-full overflow-visible" preserveAspectRatio="none" viewBox={`0 0 ${W} ${H}`}>
          {stages.map((_, i) => {
            // One shape per Stage, so that its Ramp and steady parts show no seam.
            const ps = parts.filter((p) => p.stage === i)
            if (!ps.length) return null
            const top = ps.map((p, j) => `${j ? '' : `M${x(p.x0)},${H} L${x(p.x0)},${y(p.from)} `}L${x(p.x1)},${y(p.to)}`).join(' ')
            return <path key={i} d={`${top} L${x(ps[ps.length - 1].x1)},${H} Z`} fill={fill(i)} />
          })}
          {parts.map((p) => (
            <g key={`${p.stage}-${p.phase}`}>
              <path
                d={`M${x(p.x0)},${y(p.from)} L${x(p.x1)},${y(p.to)}`}
                fill="none"
                stroke={solid(p.stage) ? 'var(--accent)' : 'var(--muted)'}
                strokeDasharray={solid(p.stage) ? undefined : '5 5'}
                strokeWidth={2}
                vectorEffect="non-scaling-stroke"
              />
            </g>
          ))}
          {stages.map((s, i) => s.duration === 0 && <line key={i} stroke="var(--muted)" strokeDasharray="2 4" strokeWidth={1} vectorEffect="non-scaling-stroke" x1={x(ends[i])} x2={x(ends[i])} y1={0} y2={H} />)}
          <line stroke="var(--border)" strokeWidth={1} vectorEffect="non-scaling-stroke" x1={0} x2={W} y1={H} y2={H} />
        </svg>
        {labels.map(
          (l) =>
            l && (
              <span
                key={l.i}
                aria-hidden
                className={`num absolute -translate-y-full truncate pb-1 ps-1.5 text-xs font-semibold ${l.i === selected ? 'text-accent' : 'text-muted'}`}
                style={{ left: pct(l.x0), top: `${(l.top / H) * 100}%`, maxWidth: pct(l.x1 - l.x0) }}
              >
                {l.text}
              </span>
            ),
        )}
        {now !== undefined && (
          <div aria-hidden className="absolute bottom-0 top-0 w-px bg-foreground" style={{ left: pct(Math.min(now, t)) }}>
            <span className="now-dot absolute -top-1 left-1/2 size-2 -translate-x-1/2 rounded-full bg-foreground" />
            <span className="num absolute left-2 -top-1.5 whitespace-nowrap text-xs font-semibold">now</span>
          </div>
        )}
      </div>
      <div aria-hidden className="num relative mt-1 h-4 text-xs text-muted">
        <span className="absolute left-0">0</span>
        {ends.map((e, i) => (
          <span key={i} className={`absolute whitespace-nowrap ${i === ends.length - 1 ? '-translate-x-full' : '-translate-x-1/2'}`} style={{ left: pct(e) }}>
            {stages[i].duration > 0 || stages[i].status === 'done' ? span(e) : ''}
          </span>
        ))}
      </div>
      {onSelect && (
        <Tabs className="mt-3" selectedKey={String(selected)} onSelectionChange={(k) => onSelect(Number(k))}>
          <Tabs.ListContainer>
            <Tabs.List aria-label="Stage to show" className="flex w-full p-0">
              {stages.map((s, i) => (
                <Tabs.Tab key={i} className="min-w-0 px-1" id={String(i)} isDisabled={s.status === 'planned'} style={{ flex: `${s.length} 1 0` }}>
                  <span className="truncate">Stage {i + 1}</span>
                  <Tabs.Indicator />
                </Tabs.Tab>
              ))}
            </Tabs.List>
          </Tabs.ListContainer>
        </Tabs>
      )}
    </div>
  )
}
