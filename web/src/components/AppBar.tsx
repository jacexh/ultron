import { Chip, Switch, Tabs } from '@heroui/react'
import { useEffect, useState } from 'react'

export type PageId = 'run' | 'workers'

function useTheme(): [boolean, (dark: boolean) => void] {
  const [dark, setDark] = useState(() => document.documentElement.classList.contains('dark'))
  useEffect(() => {
    const m = dark ? 'dark' : 'light'
    document.documentElement.className = m
    document.documentElement.dataset.theme = m
  }, [dark])
  return [
    dark,
    (d) => {
      localStorage.setItem('ultron-theme', d ? 'dark' : 'light')
      setDark(d)
    },
  ]
}

interface Props {
  page: PageId
  setPage: (p: PageId) => void
  online?: number
  running: boolean
  connected: boolean
}

/** The bar on top: the brand, the two pages, the theme. */
export function AppBar({ page, setPage, online, running, connected }: Props) {
  const [dark, setDark] = useTheme()
  return (
    <header className="sticky top-0 z-10 border-b border-separator bg-surface">
      <div className="mx-auto flex max-w-[1180px] flex-wrap items-center gap-x-6 gap-y-2 px-6 py-3">
        <span className="flex items-center gap-2.5 pe-2">
          <span aria-hidden className="brand flex size-9 items-center justify-center rounded-xl bg-foreground pb-0.5 text-[26px] leading-none text-background">
            u
          </span>
          <span className="brand text-[26px] leading-none">ultron</span>
        </span>
        <Tabs selectedKey={page} variant="secondary" onSelectionChange={(k) => setPage(String(k) as PageId)}>
          <Tabs.ListContainer>
            <Tabs.List aria-label="Pages">
              <Tabs.Tab id="run">
                Run
                {running && (
                  <Chip className="ms-2" color="accent" size="sm" variant="soft">
                    Live
                  </Chip>
                )}
                <Tabs.Indicator />
              </Tabs.Tab>
              <Tabs.Tab id="workers">
                Workers
                {online !== undefined && (
                  <Chip className="num ms-2" size="sm" variant="soft">
                    {online}
                  </Chip>
                )}
                <Tabs.Indicator />
              </Tabs.Tab>
            </Tabs.List>
          </Tabs.ListContainer>
        </Tabs>
        <div className="ml-auto flex items-center gap-4">
          {!connected && (
            <Chip color="warning" size="sm" variant="soft">
              Reconnecting…
            </Chip>
          )}
          <Switch isSelected={dark} size="sm" onChange={setDark}>
            <Switch.Content>
              <Switch.Control>
                <Switch.Thumb />
              </Switch.Control>
              Dark
            </Switch.Content>
          </Switch>
        </div>
      </div>
    </header>
  )
}
