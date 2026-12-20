import { useCallback, useEffect, useReducer, useState } from 'react'
import type { Backend } from './api/backend'
import { emptyModel, reduce } from './api/store'
import { AppBar, type PageId } from './components/AppBar'
import { Page, PageTitle } from './components/Page'
import { RunPage } from './pages/RunPage'
import { WorkersPage } from './pages/WorkersPage'

const pageOf = (path: string): PageId => (path.replace(/\/+$/, '').endsWith('/workers') ? 'workers' : 'run')

/** The page in the address: / is the Run page, /workers the Workers page. */
function usePage(): [PageId, (p: PageId) => void] {
  const [page, setPage] = useState<PageId>(() => pageOf(location.pathname))
  useEffect(() => {
    const onPop = () => setPage(pageOf(location.pathname))
    addEventListener('popstate', onPop)
    return () => removeEventListener('popstate', onPop)
  }, [])
  const go = useCallback((p: PageId) => {
    setPage(p)
    const path = p === 'workers' ? '/workers' : '/'
    if (location.pathname !== path) history.pushState(null, '', path)
  }, [])
  return [page, go]
}

export function App({ backend }: { backend: Backend }) {
  const [model, dispatch] = useReducer(reduce, emptyModel)
  const [connected, setConnected] = useState(true)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [page, setPage] = usePage()

  // The full state once, then what the server pushes.
  useEffect(() => {
    let live = true
    backend.getRun().then(
      (run) => live && dispatch({ type: 'fetched', run }),
      (e: Error) => live && setLoadError(e.message),
    )
    backend.getWorkers().then((workers) => live && dispatch({ type: 'fetchedWorkers', workers }), () => {})
    const stop = backend.subscribe((push) => dispatch({ type: 'push', push }), setConnected)
    return () => {
      live = false
      stop()
    }
  }, [backend])

  return (
    <div className="min-h-screen">
      <AppBar connected={connected} online={model.workers?.online.length} page={page} running={model.run?.state === 'running'} setPage={setPage} />
      {/* The Run page stays mounted while hidden, so a Plan being edited survives a visit to the Workers page. */}
      <div hidden={page !== 'run'}>
        {model.run ? (
          <RunPage backend={backend} dispatch={dispatch} goWorkers={() => setPage('workers')} model={model} />
        ) : (
          <Page>{loadError && <PageTitle sub={loadError} title="The controller cannot be reached" tone="danger" />}</Page>
        )}
      </div>
      {page === 'workers' && <WorkersPage model={model} />}
    </div>
  )
}
