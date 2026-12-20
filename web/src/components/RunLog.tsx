import { Button, Chip, Disclosure, Table } from '@heroui/react'
import type { RunEvent } from '../api/types'
import { isSet, sentence, timeOfDay } from '../lib/format'
import { eventCount } from '../lib/run'

/** Everything that happened in the Run, folded at the bottom of the page. */
export function RunLog({ events }: { events: RunEvent[] }) {
  return (
    <Disclosure>
      <Disclosure.Heading>
        <Button slot="trigger" variant="ghost">
          Run log, {eventCount(events.length)}
          <Disclosure.Indicator />
        </Button>
      </Disclosure.Heading>
      <Disclosure.Content>
        <Table className="mt-2" variant="secondary">
          <Table.ScrollContainer>
            <Table.Content aria-label="Run log">
              <Table.Header>
                <Table.Column className="w-28">Time</Table.Column>
                <Table.Column isRowHeader>What happened</Table.Column>
              </Table.Header>
              <Table.Body renderEmptyState={() => <div className="py-4 text-center text-sm text-muted">Nothing yet.</div>}>
                {events.map((e, i) => (
                  <Table.Row key={i} id={i}>
                    <Table.Cell className="num text-muted">{isSet(e.Time) ? timeOfDay(e.Time) : ''}</Table.Cell>
                    <Table.Cell>
                      {e.Kind === 'warning' && (
                        <Chip className="me-2" color="warning" size="sm" variant="soft">
                          Warning
                        </Chip>
                      )}
                      {sentence(e.Message)}
                    </Table.Cell>
                  </Table.Row>
                ))}
              </Table.Body>
            </Table.Content>
          </Table.ScrollContainer>
        </Table>
      </Disclosure.Content>
    </Disclosure>
  )
}
