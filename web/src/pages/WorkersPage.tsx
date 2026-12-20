import { Chip, Table, Typography } from '@heroui/react'
import type { Model } from '../api/store'
import type { Worker } from '../api/types'
import { Page, PageTitle } from '../components/Page'
import { count, isSet, list, ms, timeOfDay } from '../lib/format'

/** "gen-03 left the run at 14:09:40 (disconnected)." */
function leftSentence(left: Worker[]): string {
  const one = (w: Worker) => `${w.Name}${isSet(w.LeaveTime) ? ` at ${timeOfDay(w.LeaveTime)}` : ''}${w.LeaveReason ? ` (${w.LeaveReason})` : ''}`
  if (left.length === 1) {
    const w = left[0]
    return `${w.Name} left the run${isSet(w.LeaveTime) ? ` at ${timeOfDay(w.LeaveTime)}` : ''}${w.LeaveReason ? ` (${w.LeaveReason})` : ''}.`
  }
  return `${left.length} workers left the run: ${list(left.map(one))}.`
}

/** The names of the Workers that were warned about for Start Lag in the Run. */
function lagging(model: Model): Set<string> {
  const names = new Set<string>()
  for (const e of model.run?.report?.Events ?? []) {
    const m = e.Kind === 'warning' && /^worker (.+): Start Lag/.exec(e.Message)
    if (m) names.add(m[1])
  }
  return names
}

function Status({ w, slow }: { w: Worker; slow: boolean }) {
  if (slow && w.Status === 'running')
    return (
      <Chip color="warning" size="sm" variant="soft">
        Cannot keep up
      </Chip>
    )
  return w.Status === 'running' ? (
    <Chip color="success" size="sm" variant="soft">
      Running
    </Chip>
  ) : (
    <Chip size="sm" variant="soft">
      Ready
    </Chip>
  )
}

export function WorkersPage({ model }: { model: Model }) {
  const online = model.workers?.online ?? []
  const left = model.workers?.left ?? []
  const slow = lagging(model)
  const sub = [`${online.length} online.`, left.length ? leftSentence(left) : ''].filter(Boolean).join(' ')
  return (
    <Page>
      <PageTitle sub={model.workers ? sub : undefined} title="Workers" />
      {model.workers && online.length === 0 ? (
        <Typography color="muted">No workers are online. Start one pointed at this controller, and it shows up here.</Typography>
      ) : (
        <Table variant="secondary">
          <Table.ScrollContainer>
            <Table.Content aria-label="Online workers" className="num min-w-[520px]">
              <Table.Header>
                <Table.Column isRowHeader>Name</Table.Column>
                <Table.Column className="text-end">Virtual users</Table.Column>
                <Table.Column className="text-end">Start lag, ms</Table.Column>
                <Table.Column className="text-end">Status</Table.Column>
              </Table.Header>
              <Table.Body>
                {online.map((w) => (
                  <Table.Row key={w.Index} id={w.Index}>
                    <Table.Cell className="font-semibold">{w.Name}</Table.Cell>
                    <Table.Cell className="text-end">{count(w.VirtualUsers)}</Table.Cell>
                    <Table.Cell className="text-end">{ms(w.StartLag)}</Table.Cell>
                    <Table.Cell className="text-end">
                      <Status slow={slow.has(w.Name)} w={w} />
                    </Table.Cell>
                  </Table.Row>
                ))}
              </Table.Body>
            </Table.Content>
          </Table.ScrollContainer>
        </Table>
      )}
    </Page>
  )
}
