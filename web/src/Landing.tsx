import { useState } from 'react'
import botFeatures from '../../bench/results/replay-bot-features.json'
import blankPolicy from '../../bench/results/replay-blank-policy.json'
import failover from '../../bench/results/failover.json'
import falseAlarms from '../../bench/results/false-alarms.json'
import fanout from '../../bench/results/fanout.json'
import killswitch from '../../bench/results/replay-killswitch.json'
import { recorded, token } from './api'
import { Harbour, Mark } from './Harbour'

// Every number on this page is read from bench/results, where the replays and
// benchmarks write them. Nothing here is typed in by hand.
const outages = [
  {
    name: 'A valid switch',
    source: 'Cloudflare, 5 December 2025',
    text: 'Turning off a test rule is valid, and breaks only the old proxy version that a tenth of the servers still run.',
    results: killswitch,
  },
  {
    name: 'A file that doubled',
    source: 'Cloudflare, 18 November 2025',
    text: 'A generated file outgrows a fixed limit. New proxies crash, old ones quietly give wrong answers.',
    results: botFeatures,
  },
  {
    name: 'A blank field',
    source: 'Google Cloud, 12 June 2025',
    text: 'A policy arrives with an empty region, and every process that loads it crashes.',
    results: blankPolicy,
  },
]
const modes = [
  { mode: 'push to all', title: 'Pushed to every server', note: 'How config usually ships.' },
  { mode: 'tidegate, guards off', title: 'Tidegate without file checks', note: 'As if nobody had foreseen this problem.' },
  { mode: 'tidegate, full', title: 'Tidegate', note: 'File checks, waves and automatic undo.' },
]
export const repository = 'https://github.com/AyushChanduka9/tidegate'
const int = (n: number) => n.toLocaleString('en-US')

const steps = [
  { name: 'Check the file', text: 'Schema, size, growth and item count. A file that breaks a rule never reaches a server.' },
  { name: 'Set the pace', text: 'A risk score looks at who depends on the setting, and picks how slowly it goes out.' },
  { name: 'Open one gate', text: 'The first wave takes at least one server of every kind, so a bug in one version or region has nowhere to hide.' },
  { name: 'Compare', text: 'Servers with the change are measured against those without it, at the same moment. No data never counts as good.' },
  { name: 'Open the rest, or go back', text: 'Waves grow until everyone has it. If one fails, every server returns to the old version and the file is blocked.' },
]

const failures = [
  { what: 'The control plane dies', then: 'Another copy carries on from the last saved step. A server that crashes on the new file restores the old one alone.' },
  { what: 'The metrics disappear', then: 'The rollout pauses. It continues when the numbers are back and a person says so.' },
  { what: 'The database is unreachable', then: 'Servers keep running on the config they have. The rollout resumes without skipping or repeating a wave.' },
]

export function Landing() {
  const app = token.get() ? '#/overview' : '#/signin'
  return (
    <div className="landing">
      <header className="top">
        <a className="brand" href="#/">
          <Mark /> Tidegate
        </a>
        <div>
          <a className="button plain" href={repository}>
            Source code
          </a>
          <a className="button light" href={app}>
            {token.get() ? 'Open dashboard' : 'Sign in'}
          </a>
        </div>
      </header>
      <section className="hero">
        <div className="pitch">
          <h1>Ship config changes without taking everything down</h1>
          <p>Tidegate lets a change through to a few servers, compares them with the rest, and takes it back by itself when something breaks.</p>
          <div className="choices">
            <a className="button coral" href={app}>
              See it catch an outage
            </a>
            {recorded && (
              <a className="button deep" href={`${import.meta.env.BASE_URL}demo.mp4`}>
                Watch the video
              </a>
            )}
          </div>
        </div>
        <Harbour />
      </section>
      <Compare />
      <section className="band steps">
        <h2>What happens to a change</h2>
        <ol>
          {steps.map((s, i) => (
            <li key={s.name}>
              <i style={{ height: `${[6, 6, 12, 45, 100][i]}%` }} aria-hidden="true" />
              <h3>{s.name}</h3>
              <p>{s.text}</p>
            </li>
          ))}
        </ol>
      </section>
      <section className="band figures">
        <h2>Measured, not promised</h2>
        <dl>
          <div>
            <dt>to reach {int(fanout.agents)} servers, for 99% of them</dt>
            <dd>{Math.round(fanout.p99_ms)} ms</dd>
          </div>
          <div>
            <dt>until another copy takes over a killed control plane, typically</dt>
            <dd>{failover.p50_seconds.toFixed(1)} s</dd>
          </div>
          <div>
            <dt>waves skipped or repeated in {failover.runs} forced takeovers</dt>
            <dd>{failover.waves_skipped_or_repeated}</dd>
          </div>
          <div>
            <dt>of {falseAlarms.rollouts} harmless rollouts stopped by mistake</dt>
            <dd>{falseAlarms.false_alarms}</dd>
          </div>
        </dl>
        <p className="small">Measured on one laptop with simulated services. Anyone can repeat it with one command from the repository.</p>
      </section>
      <section className="band failures">
        <h2>When Tidegate itself is in trouble</h2>
        <ul>
          {failures.map((f) => (
            <li key={f.what}>
              <h3>{f.what}</h3>
              <p>{f.then}</p>
            </li>
          ))}
        </ul>
      </section>
      <section className="band last">
        <h2>Break something on purpose</h2>
        <p>The demo runs six services and ten ready-made changes, from harmless to harmful. Launch one and watch the fleet.</p>
        <a className="button coral" href={app}>
          Open the demo
        </a>
      </section>
      <footer className="band">
        <span className="brand">
          <Mark size={20} /> Tidegate
        </span>
        <p>The replays imitate published failure modes with small programs written for this project. They are not affiliated with the companies named.</p>
      </footer>
    </div>
  )
}

function Compare() {
  const [n, setN] = useState(0)
  const [run, setRun] = useState(0)
  const o = outages[n]!
  return (
    <section className="band compare">
      <h2>The same mistake, three ways</h2>
      <div className="pick" role="group" aria-label="Outage">
        {outages.map((x, i) => (
          <button key={x.name} aria-pressed={i === n} onClick={() => (setN(i), setRun(run + 1))}>
            <strong>{x.name}</strong>
            <span>{x.source}</span>
          </button>
        ))}
      </div>
      <p className="story">
        {o.text}{' '}
        <button className="link" onClick={() => setRun(run + 1)}>
          Play again
        </button>
      </p>
      <div className="fleets" key={run}>
        {modes.map((m) => {
          const r = o.results.find((x) => x.mode === m.mode)!
          const harm = r.failed_requests + r.wrong_answers
          return (
            <article key={m.mode}>
              <h3>{m.title}</h3>
              <p>{m.note}</p>
              <ul className="dots" aria-label={`${r.exposed} of ${r.fleet} servers got the bad file`}>
                {Array.from({ length: r.fleet }, (_, i) => (
                  // 7 has no common factor with 40, so this scatters the hits
                  <li key={i} className={(i * 7 + 11) % r.fleet < r.exposed ? 'hit' : ''} style={{ animationDelay: `${r.exposed > 20 ? 300 + i * 12 : 500 + i * 20}ms` }} />
                ))}
              </ul>
              <p className="big">
                {r.exposed} of {r.fleet}
              </p>
              <p>
                servers got the bad file.{' '}
                {harm === 0
                  ? 'No request was harmed.'
                  : `${int(harm)} requests failed or got a wrong answer, and it ${r.recovered ? `took ${Math.round(r.recovery_seconds)} s to recover` : `was still broken after ${r.window_seconds} s`}.`}
              </p>
            </article>
          )
        })}
      </div>
    </section>
  )
}
