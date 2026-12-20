import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { httpBackend } from './api/backend'
import { App } from './App'
import './index.css'

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App backend={httpBackend()} />
  </StrictMode>,
)
