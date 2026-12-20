import { render } from '@testing-library/react'
import { App } from '../App'
import { FakeBackend } from './fake'

/** Opens the app at path against backend. */
export function open(backend: FakeBackend, path = '/') {
  history.replaceState(null, '', path)
  return render(<App backend={backend} />)
}
