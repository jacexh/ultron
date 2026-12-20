import { Switch, Table, Typography } from '@heroui/react'
import { useState } from 'react'
import { count, ms, percent, rate } from '../lib/format'
import type { StageView } from '../lib/run'

const num = (v: number | undefined, f: (v: number) => string) => (v === undefined ? '' : f(v))

/** The figures of a Stage's steady part: one row per Attacker, its Steps indented beneath. */
export function StatsTable({ view }: { view: StageView }) {
  const [all, setAll] = useState(false)
  const label = `Figures of stage ${view.index + 1}`
  return (
    <section className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <Typography className="display" type="h3">
          Stage {view.index + 1}, {view.target}
        </Typography>
        <Switch isSelected={all} size="sm" onChange={setAll}>
          <Switch.Content>
            <Switch.Control>
              <Switch.Thumb />
            </Switch.Control>
            Show all columns
          </Switch.Content>
        </Switch>
      </div>
      <Table variant="secondary">
        <Table.ScrollContainer>
          <Table.Content key={String(all)} aria-label={label} className="num min-w-[560px]">
            <Table.Header>
              <Table.Column isRowHeader>Attacker</Table.Column>
              <Table.Column className="text-end">Attacks</Table.Column>
              <Table.Column className="text-end">Failure ratio</Table.Column>
              {all && <Table.Column className="text-end">Throughput</Table.Column>}
              <Table.Column className="text-end">p50, ms</Table.Column>
              {all && <Table.Column className="text-end">p95, ms</Table.Column>}
              <Table.Column className="text-end">p99, ms</Table.Column>
              {all && <Table.Column className="text-end">Max, ms</Table.Column>}
            </Table.Header>
            <Table.Body renderEmptyState={() => <div className="py-6 text-center text-sm text-muted">{view.pending ? 'Its steady part has not started yet.' : 'No attacks yet.'}</div>}>
              {view.rows.map((r, i) => (
                <Table.Row key={`${i}-${r.name}`} id={`${i}-${r.name}`}>
                  <Table.Cell className={r.step ? 'ps-9 text-muted' : 'font-semibold'}>{r.name}</Table.Cell>
                  <Table.Cell className="text-end">{count(r.attacks)}</Table.Cell>
                  <Table.Cell className="text-end">{num(r.failureRatio, percent)}</Table.Cell>
                  {all && <Table.Cell className="text-end">{num(r.throughput, rate)}</Table.Cell>}
                  <Table.Cell className="text-end">{num(r.p50, ms)}</Table.Cell>
                  {all && <Table.Cell className="text-end">{num(r.p95, ms)}</Table.Cell>}
                  <Table.Cell className="text-end font-semibold">{num(r.p99, ms)}</Table.Cell>
                  {all && <Table.Cell className="text-end">{num(r.max, ms)}</Table.Cell>}
                </Table.Row>
              ))}
            </Table.Body>
          </Table.Content>
        </Table.ScrollContainer>
      </Table>
      {!view.final && !view.pending && (
        <Typography color="muted" type="body-xs">
          So far: attacks add up the steady part; throughput and percentiles are those of the latest report. The figures are final once the stage is over.
        </Typography>
      )}
    </section>
  )
}
