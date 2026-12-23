import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import './app/styles.css'
// The site's theme goes after the base styles so its colours and shapes win.
import './app/theme.css'
import { Root } from './app/Root'

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <Root />
  </StrictMode>,
)
