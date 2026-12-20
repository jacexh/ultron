import { Typography } from '@heroui/react'
import type { ReactNode } from 'react'

export const Page = ({ children }: { children: ReactNode }) => (
  <main className="mx-auto flex max-w-[1180px] flex-col gap-8 px-6 pb-24 pt-8">{children}</main>
)

export type Tone = 'danger' | 'success' | 'accent' | 'warning'

const dot: Record<Tone, string> = { danger: 'bg-danger', success: 'bg-success', accent: 'bg-accent', warning: 'bg-warning' }

/** The heading of a page: a title that says it all, a subtitle, and the page's actions. */
export function PageTitle({ title, sub, aside, tone }: { title: string; sub?: ReactNode; aside?: ReactNode; tone?: Tone }) {
  return (
    <div className="flex flex-wrap items-end justify-between gap-4">
      <div className="min-w-0">
        <Typography className="display flex items-center gap-3 text-balance" type="h2">
          {tone && <span aria-hidden className={`inline-block size-3 shrink-0 rounded-full ${dot[tone]}`} />}
          {title}
        </Typography>
        {sub && (
          <Typography className="mt-1 max-w-[72ch]" color="muted" type="body-sm">
            {sub}
          </Typography>
        )}
      </div>
      {aside}
    </div>
  )
}
