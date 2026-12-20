import { Button } from '@heroui/react'
import type { Backend } from '../api/backend'
import type { Model } from '../api/store'
import { Page, PageTitle } from '../components/Page'

interface Props {
  model: Model
  backend: Backend
  goWorkers: () => void
  onPlan: () => void
}

/** A Run, live or finished. */
export function RunView({ model, backend, onPlan }: Props) {
  const live = model.run?.state === 'running'
  return (
    <Page>
      <PageTitle
        aside={
          live ? (
            <Button variant="danger" onPress={() => backend.stopRun()}>
              Stop run
            </Button>
          ) : (
            <Button variant="primary" onPress={onPlan}>
              Plan another run
            </Button>
          )
        }
        title="Run"
      />
    </Page>
  )
}
