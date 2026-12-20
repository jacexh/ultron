import type { Dispatch } from 'react'
import type { Backend } from '../api/backend'
import type { Action, Model } from '../api/store'
import { Page } from '../components/Page'

interface Props {
  model: Model
  backend: Backend
  dispatch: Dispatch<Action>
  goWorkers: () => void
}

export function RunPage(_: Props) {
  return <Page>{null}</Page>
}
