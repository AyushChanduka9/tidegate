import { useState } from 'react'
import { call, KeySummary, PublishResult, Scenario, recorded, useDemo } from './api'
import { State } from './parts'

const LAUNCHED = 'tidegate-launched'
const launched = (): Record<string, string> => JSON.parse(sessionStorage.getItem(LAUNCHED) ?? '{}')

/** The scenario behind a rollout, if it was launched in this tab. */
export function useScenarioOf(rolloutId?: string): Scenario | undefined {
  const demo = useDemo()
  return rolloutId ? demo?.scenarios.find((s) => s.id === launched()[rolloutId]) : undefined
}

export function Scenarios({ keys, only }: { keys: KeySummary[]; only?: string }) {
  const demo = useDemo()
  if (!demo) return null
  const list = demo.scenarios.filter((s) => !only || s.key === only)
  if (list.length === 0) return null
  return (
    <section className="scenarios">
      <h2>{only ? 'Scenarios for this service' : 'Run a scenario'}</h2>
      {!only && <p className="muted">{recorded ? 'Each one plays back what the real system did.' : 'Each one publishes a real change to the demo fleet.'} Bake times are ten times shorter than in production.</p>}
      <ul>
        {list.map((s) => (
          <Card key={s.id} s={s} summary={keys.find((k) => k.env === s.env && k.key === s.key)} />
        ))}
      </ul>
    </section>
  )
}

function Card({ s, summary }: { s: Scenario; summary?: KeySummary }) {
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const blocked = !summary ? 'The demo fleet is still starting.' : summary.frozenReason ? 'Frozen. Unfreeze it on the Config page.' : summary.activeRolloutId ? 'Another rollout is under way.' : ''
  const launch = async () => {
    setBusy(true)
    setError('')
    try {
      // A new revision makes a new version, so a scenario can run again.
      const bytes = new TextEncoder().encode(JSON.stringify({ ...s.content, revision: Math.floor(Date.now() / 1000) }))
      const r = await call<PublishResult>('Publish', { env: s.env, key: s.key, content: btoa(String.fromCharCode(...bytes)), emergencyReason: s.emergency })
      if (!r.rolloutId) throw new Error(r.message)
      sessionStorage.setItem(LAUNCHED, JSON.stringify({ ...launched(), [r.rolloutId]: s.id }))
      location.hash = `#/fleet/${s.env}/${s.key}`
      scrollTo({ top: 0 })
    } catch (e) {
      setError((e as Error).message)
    }
    setBusy(false)
  }
  return (
    <li>
      <h3>{s.title}</h3>
      <p>{s.what}</p>
      <p className="expect">
        Ends as <State value={s.expect} />
      </p>
      <div className="go">
        <button className="primary" disabled={busy || blocked !== ''} onClick={launch} aria-label={`Launch: ${s.title}`}>
          Launch
        </button>
        <span className={error ? 'problem' : 'muted'} role={error ? 'alert' : undefined}>
          {error || blocked || s.key}
        </span>
      </div>
    </li>
  )
}
