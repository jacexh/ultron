import { Alert, Button, buttonVariants, Surface } from '@heroui/react'
import { useEffect, useState } from 'react'
import type { Backend } from '../api/backend'
import type { Model } from '../api/store'
import { LoadCurve } from '../components/LoadCurve'
import { Page, PageTitle } from '../components/Page'
import { Problem } from '../components/Problem'
import { RunLog } from '../components/RunLog'
import { StatsTable } from '../components/StatsTable'
import { Trends } from '../components/Trends'
import { isSet, sentence } from '../lib/format'
import { alerts, conclusion, initialStage, runCurve, stageView } from '../lib/run'

/** The server's clock now, ticking every second while the Run is live. */
function useServerNow(model: Model, live: boolean): number {
  const [localNow, setLocalNow] = useState(() => Date.now())
  useEffect(() => {
    if (!live) return
    const id = setInterval(() => setLocalNow(Date.now()), 1000)
    return () => clearInterval(id)
  }, [live])
  return model.serverTime + Math.max(0, localNow - model.receivedAt)
}

interface Props {
  model: Model
  backend: Backend
  goWorkers: () => void
  onPlan: () => void
}

/** A Run, live or finished: the verdict, what to distrust, the load curve, then one Stage in detail. */
export function RunView({ model, backend, goWorkers, onPlan }: Props) {
  const run = model.run!
  const report = run.report!
  const live = run.state === 'running'
  const serverNow = useServerNow(model, live)
  const nowMs = live || !isSet(report.EndTime) ? serverNow : Date.parse(report.EndTime)
  const [stopping, setStopping] = useState(false)
  const [stopError, setStopError] = useState<string | null>(null)

  // The Stage shown: the one picked in this Run, else the current one.
  const [picked, setPicked] = useState<{ run: string; stage: number } | null>(null)
  const selected = picked?.run === report.StartTime ? picked.stage : initialStage(run)
  const view = stageView(run, selected)

  // The Attacker whose p99 is drawn: picked, else the one a p99 Threshold names.
  const [attackerPick, setAttacker] = useState<string | null>(null)
  const named = view.thresholds.find((r) => r.Spec.Kind === 'quantile' && r.Spec.Attacker && view.attackers.includes(r.Spec.Attacker))?.Spec.Attacker
  const attacker = attackerPick && view.attackers.includes(attackerPick) ? attackerPick : (named ?? view.attackers[0] ?? '')

  const c = conclusion(run, nowMs)
  const curve = runCurve(run, nowMs)
  const warnings = alerts(report)

  const stop = async () => {
    setStopping(true)
    setStopError(null)
    try {
      await backend.stopRun()
    } catch (e) {
      setStopError((e as Error).message)
    } finally {
      setStopping(false)
    }
  }

  return (
    <Page>
      <PageTitle
        aside={
          live ? (
            <Button isPending={stopping} variant="danger" onPress={stop}>
              Stop run
            </Button>
          ) : (
            <div className="flex gap-2">
              <a className={buttonVariants({ variant: 'outline' })} download href={backend.reportURL}>
                Download report
              </a>
              <Button variant="primary" onPress={onPlan}>
                Plan another run
              </Button>
            </div>
          )
        }
        sub={c.sub}
        title={c.title}
        tone={c.tone}
      />

      {live && stopError && <Problem text={stopError} title="The run did not stop" />}

      {warnings.length > 0 && (
        <Alert role="alert" status="warning">
          <Alert.Indicator />
          <Alert.Content>
            <Alert.Title>{warnings.length === 1 ? sentence(warnings[0].Message) : `${warnings.length} things may make these figures less reliable`}</Alert.Title>
            {warnings.length > 1 && (
              <Alert.Description>
                <ul className="list-disc ps-4">
                  {warnings.slice(0, 3).map((w, i) => (
                    <li key={i}>{sentence(w.Message)}</li>
                  ))}
                  {warnings.length > 3 && <li>{warnings.length - 3} more in the run log.</li>}
                </ul>
              </Alert.Description>
            )}
          </Alert.Content>
          <Button size="sm" variant="tertiary" onPress={goWorkers}>
            Show workers
          </Button>
        </Alert>
      )}

      <Surface className="rounded-3xl p-6 pt-8 shadow-surface">
        <LoadCurve now={curve.now} selected={selected} stages={curve.stages} onSelect={(stage) => setPicked({ run: report.StartTime, stage })} />
      </Surface>

      <Trends attacker={attacker} setAttacker={setAttacker} view={view} />
      <StatsTable view={view} />
      <RunLog events={report.Events ?? []} />
    </Page>
  )
}
