import { Alert, Button, Disclosure, Input, Label, Surface, Switch, TextField, Typography } from '@heroui/react'
import { type ReactNode, useEffect, useState } from 'react'
import type { Backend } from '../api/backend'
import type { Defaults, MixEntry, RunState } from '../api/types'
import { Num, Pick } from '../components/fields'
import { LoadCurve } from '../components/LoadCurve'
import { Page, PageTitle } from '../components/Page'
import { type CurveStage, layout, standInLength } from '../lib/curve'
import { quantileName, span } from '../lib/format'
import { type Condition, fromPlan, limitUnit, newKey, type PlanForm as Form, quantileConditions, type StageForm, type ThresholdForm, toPlan } from '../lib/planForm'

const modelOptions: [StageForm['model'], string][] = [
  ['closed', 'Fixed number of users'],
  ['open', 'Fixed arrival rate'],
]

function conditionOptions(current: Condition[]): [Condition, string][] {
  const qs = [...new Set([...quantileConditions, ...current.filter((c) => c.startsWith('q:'))])].sort((a, b) => Number(a.slice(2)) - Number(b.slice(2)))
  return [
    ...qs.map((q): [Condition, string] => [q, `${quantileName(Number(q.slice(2)))} at most`]),
    ['failure_ratio', 'Failure ratio at most'],
    ['throughput', 'Throughput at least'],
    ['dropped_ratio', 'Dropped at most'],
    ['no_warnings', 'No warnings'],
  ]
}

const curveStages = (stages: StageForm[]): CurveStage[] =>
  stages.map((s) => {
    const ramp = Math.max(0, s.rampSeconds) * 1e9
    const duration = Math.max(0, s.minutes) * 60e9
    return { model: s.model, target: Math.max(0, s.target), ramp, duration, attacks: s.attacks, length: duration || standInLength(ramp), status: 'planned' }
  })

function Folded({ title, children }: { title: string; children: ReactNode }) {
  return (
    <Disclosure>
      <Disclosure.Heading>
        <Button slot="trigger" variant="ghost">
          {title}
          <Disclosure.Indicator />
        </Button>
      </Disclosure.Heading>
      <Disclosure.Content>{children}</Disclosure.Content>
    </Disclosure>
  )
}

function MixList({ mix }: { mix: MixEntry[] }) {
  if (!mix.length) return <Typography color="muted" type="body-sm">The Mix is known once a worker is online.</Typography>
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm">
      <span className="text-muted">Mix, defined in the program:</span>
      <ul aria-label="Mix" className="flex flex-wrap gap-x-3">
        {mix.map((m) => (
          <li key={m.Name} className="num">
            <span className="font-semibold">{m.Name}</span>
            <span className="text-muted">×{m.Weight}</span>
          </li>
        ))}
      </ul>
    </div>
  )
}

interface Props {
  backend: Backend
  online: number
  onStarted: (run: RunState) => void
}

/** A Plan to start: the program's, as edited here for this Run only. */
export function PlanForm({ backend, online, onStarted }: Props) {
  const [defaults, setDefaults] = useState<Defaults | null>(null)
  const [form, setForm] = useState<Form | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [pending, setPending] = useState(false)

  useEffect(() => {
    let live = true
    backend.getDefaults().then(
      (d) => {
        if (!live) return
        setDefaults(d)
        setForm(fromPlan(d.plan, d.expectedWorkers))
      },
      (e: Error) => live && setError(e.message),
    )
    return () => {
      live = false
    }
  }, [backend])

  if (!form || !defaults) {
    return (
      <Page>
        <PageTitle title="Plan a run" />
        {error && <Problem text={error} title="The plan defined in the program could not be loaded" />}
      </Page>
    )
  }

  const set = (patch: Partial<Form>) => setForm({ ...form, ...patch })
  const editStage = (key: number, patch: Partial<StageForm>) => set({ stages: form.stages.map((s) => (s.key === key ? { ...s, ...patch } : s)) })
  const editThreshold = (key: number, patch: Partial<ThresholdForm>) => set({ thresholds: form.thresholds.map((t) => (t.key === key ? { ...t, ...patch } : t)) })
  const stages = curveStages(form.stages)
  const bounded = form.stages.every((s) => s.minutes > 0)
  const attackers: [string, string][] = [['', 'All attackers'], ...defaults.mix.map((m): [string, string] => [m.Name, m.Name])]
  const conditions = conditionOptions(form.thresholds.map((t) => t.condition))
  const scopes: ['all' | `${number}`, string][] = [['all', 'Every stage'], ...form.stages.map((s, i): [`${number}`, string] => [`${s.key}`, `Stage ${i + 1}`])]
  const cols = 'grid items-center gap-3 sm:grid-cols-[64px_1.4fr_1.2fr_1fr_1fr_auto]'

  const start = async () => {
    setPending(true)
    setError(null)
    try {
      const run = await backend.startRun({ plan: toPlan(form), ...(form.expectedWorkers > 0 ? { expectedWorkers: form.expectedWorkers } : {}) })
      onStarted(run)
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setPending(false)
    }
  }

  const wanted = Math.max(form.expectedWorkers, 1)
  return (
    <Page>
      <PageTitle
        aside={
          <TextField className="w-64" value={form.name} onChange={(name) => set({ name })}>
            <Label>Plan name</Label>
            <Input />
          </TextField>
        }
        title="Plan a run"
      />

      <Surface className="flex flex-col gap-6 rounded-3xl p-6 pt-8 shadow-surface">
        <LoadCurve height={140} preview stages={stages} />
        <div className="flex flex-col gap-3">
          <div aria-hidden className={`${cols} text-sm text-muted max-sm:hidden`}>
            <span />
            <span>Load model</span>
            <span>Target</span>
            <span>Length</span>
            <span>Of which ramp</span>
            <span className="w-[72px]" />
          </div>
          {form.stages.map((s, i) => (
            <div key={s.key} className={cols}>
              <span className="text-sm font-semibold">Stage {i + 1}</span>
              <Pick
                ariaLabel={`Stage ${i + 1} load model`}
                options={modelOptions}
                value={s.model}
                onChange={(model) => model !== s.model && editStage(s.key, { model, target: model === 'open' ? 100 : 10 })}
              />
              <Num ariaLabel={`Stage ${i + 1} target`} integer={s.model === 'closed'} unit={s.model === 'closed' ? 'users' : 'per second'} value={s.target} onChange={(target) => editStage(s.key, { target })} />
              <Num ariaLabel={`Stage ${i + 1} length`} unit="min" value={s.minutes} onChange={(minutes) => editStage(s.key, { minutes })} />
              <Num ariaLabel={`Stage ${i + 1} ramp`} unit="s" value={s.rampSeconds} onChange={(rampSeconds) => editStage(s.key, { rampSeconds })} />
              <Button
                aria-label={`Remove stage ${i + 1}`}
                className="w-[72px]"
                isDisabled={form.stages.length === 1}
                size="sm"
                variant="ghost"
                onPress={() => set({ stages: form.stages.filter((x) => x.key !== s.key), thresholds: form.thresholds.filter((t) => t.scope !== s.key) })}
              >
                Remove
              </Button>
            </div>
          ))}
          <div className="flex flex-wrap items-center justify-between gap-3">
            <Button size="sm" variant="secondary" onPress={() => set({ stages: [...form.stages, { ...form.stages[form.stages.length - 1], key: newKey() }] })}>
              Add stage
            </Button>
            <MixList mix={defaults.mix} />
          </div>
          <Typography color="muted" type="body-xs">
            A length of 0 runs the stage until it is stopped; only the last stage may do so.
          </Typography>
        </div>
      </Surface>

      <div className="flex flex-col gap-2">
        <Folded title={`Thresholds, ${form.thresholds.length} set`}>
          <Surface className="mt-2 flex flex-col gap-3 rounded-3xl p-6 shadow-surface">
            <Typography color="muted" type="body-sm">
              Judged on the steady part of each stage. The run passes only if every one is met.
            </Typography>
            {form.thresholds.map((t, i) => {
              const n = i + 1
              const anyAttacker = t.condition === 'dropped_ratio' || t.condition === 'no_warnings'
              return (
                <div key={t.key} className="grid items-center gap-3 lg:grid-cols-[1fr_1.1fr_1.3fr_1fr_auto_auto]">
                  <Pick ariaLabel={`Threshold ${n} applies to`} options={scopes} value={t.scope === 'all' ? 'all' : `${t.scope}`} onChange={(v) => editThreshold(t.key, { scope: v === 'all' ? 'all' : Number(v) })} />
                  <Pick ariaLabel={`Threshold ${n} attacker`} isDisabled={anyAttacker} options={attackers} value={anyAttacker ? '' : t.attacker} onChange={(attacker) => editThreshold(t.key, { attacker })} />
                  <Pick ariaLabel={`Threshold ${n} condition`} options={conditions} value={t.condition} onChange={(condition) => editThreshold(t.key, { condition })} />
                  {t.condition === 'no_warnings' ? <span /> : <Num ariaLabel={`Threshold ${n} limit`} unit={limitUnit(t.condition)} value={t.limit} onChange={(limit) => editThreshold(t.key, { limit })} />}
                  <Switch aria-label={`Threshold ${n}: stop the run if not met`} isSelected={t.abort} size="sm" onChange={(abort) => editThreshold(t.key, { abort })}>
                    <Switch.Content>
                      <Switch.Control>
                        <Switch.Thumb />
                      </Switch.Control>
                      Stop the run if not met
                    </Switch.Content>
                  </Switch>
                  <Button aria-label={`Remove threshold ${n}`} size="sm" variant="ghost" onPress={() => set({ thresholds: form.thresholds.filter((x) => x.key !== t.key) })}>
                    Remove
                  </Button>
                </div>
              )
            })}
            {form.custom.map((name) => (
              <Typography key={name} color="muted" type="body-sm">
                <span className="font-semibold text-foreground">{name}</span> is written in Go and applies only to runs started from the program.
              </Typography>
            ))}
            <div>
              <Button size="sm" variant="secondary" onPress={() => set({ thresholds: [...form.thresholds, { key: newKey(), scope: 'all', attacker: '', condition: 'q:0.99', limit: 1000, abort: false }] })}>
                Add threshold
              </Button>
            </div>
          </Surface>
        </Folded>

        <Folded title="More settings">
          <Surface className="mt-2 grid gap-4 rounded-3xl p-6 shadow-surface sm:grid-cols-2 lg:grid-cols-4">
            <Num hint="The run waits for them before it starts; 0 uses the controller's setting, or starts at once if enough workers are online." integer label="Workers to wait for" value={form.expectedWorkers} onChange={(expectedWorkers) => set({ expectedWorkers })} />
            <Num hint="Bound on every attack; 0 for none." label="Attack timeout" unit="ms" value={form.attackTimeoutMs} onChange={(attackTimeoutMs) => set({ attackTimeoutMs })} />
            {form.stages.map((s, i) =>
              s.model === 'closed' ? (
                <Num key={`${s.key}-think`} hint="Pause between two attacks of a user." label={`Stage ${i + 1} think time`} unit="ms" value={s.thinkMs} onChange={(thinkMs) => editStage(s.key, { thinkMs })} />
              ) : (
                <Num
                  key={`${s.key}-vus`}
                  hint="Busy users at most; 0 for 10 times the rate. Beyond it, attacks are dropped."
                  integer
                  label={`Stage ${i + 1} virtual user limit`}
                  value={s.maxVirtualUsers}
                  onChange={(maxVirtualUsers) => editStage(s.key, { maxVirtualUsers })}
                />
              ),
            )}
            {form.stages.map((s, i) => (
              <Num key={`${s.key}-attacks`} hint="Ends the stage after this many attacks; 0 for no limit." integer label={`Stage ${i + 1} attack limit`} value={s.attacks} onChange={(attacks) => editStage(s.key, { attacks })} />
            ))}
          </Surface>
        </Folded>
      </div>

      {error && <Problem text={error} title="The run did not start" />}

      <div className="flex flex-wrap items-center justify-between gap-4 border-t border-separator pt-5">
        <Typography className="max-w-[70ch]" color="muted" type="body-sm">
          {bounded ? `${span(layout(stages).total)} in total. ` : 'Runs until it is stopped. '}
          {online} {online === 1 ? 'worker' : 'workers'} online{online < wanted ? `; the run waits for ${wanted - online} more` : ''}.
        </Typography>
        <Button isPending={pending} size="lg" variant="primary" onPress={start}>
          Start run
        </Button>
      </div>
    </Page>
  )
}

function Problem({ title, text }: { title: string; text: string }) {
  return (
    <Alert status="danger">
      <Alert.Indicator />
      <Alert.Content>
        <Alert.Title>{title}</Alert.Title>
        <Alert.Description>{text}</Alert.Description>
      </Alert.Content>
    </Alert>
  )
}
