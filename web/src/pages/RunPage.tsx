import { type Dispatch, useState } from 'react'
import type { Backend } from '../api/backend'
import type { Action, Model } from '../api/store'
import { PlanForm } from './PlanForm'
import { RunView } from './RunView'

interface Props {
  model: Model
  backend: Backend
  dispatch: Dispatch<Action>
  goWorkers: () => void
}

/** The Run page: the plan form while there is no Run, else the Run, live or finished. */
export function RunPage({ model, backend, dispatch, goWorkers }: Props) {
  const run = model.run!
  // Planning another run after the one that started then; a Run that starts,
  // from here or elsewhere, takes over the page.
  const [planningAfter, setPlanningAfter] = useState<string | null>(null)
  const startTime = run.report?.StartTime ?? ''
  const planning = planningAfter === startTime

  if (run.state === 'idle' || (run.state === 'finished' && planning)) {
    return <PlanForm backend={backend} online={model.workers?.online.length ?? 0} onStarted={(r) => dispatch({ type: 'started', run: r })} />
  }
  return <RunView backend={backend} goWorkers={goWorkers} model={model} onPlan={() => setPlanningAfter(startTime)} />
}
