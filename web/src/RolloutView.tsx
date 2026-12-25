import { CheckResult, Event, parse, Risk, Rollout, RolloutDetail, short, Target, time, useLive, words } from './api'
import { Chart, Point } from './Chart'
import { Action, Diff, Problem, State } from './parts'

type Evaluation = { wave: number; verdict: string; reason?: string; checks: CheckResult[] | null }

export function RolloutView({ id }: { id: string }) {
  const { data, error, refresh } = useLive<RolloutDetail>('GetRollout', { id })
  if (!data) return error ? <Problem error={error} /> : <p className="empty">Loading rollout {id}…</p>
  const r = data.rollout
  const events = data.events ?? []
  const evaluations = events
    .filter((e) => e.kind === 'evaluated')
    .map((e) => ({ t: Date.parse(e.createdAt), ...parse<Evaluation>(e.dataJson)! }))
  const last = evaluations.at(-1)

  return (
    <section>
      <header className="head">
        <h1>Rollout {r.id}</h1>
        <State value={r.state} />
        <Actions r={r} done={refresh} />
      </header>
      <p className="facts">
        <a href={`#/key/${r.env}/${r.key}`}>{r.key}</a> from <code>{short(r.fromDigest)}</code> to <code>{short(r.toDigest)}</code>, published by {r.publishedBy} at{' '}
        {time(r.createdAt)}
        {r.profile && `, profile ${r.profile}`}
      </p>
      {r.reason && <p className="reason">{r.reason}</p>}
      <Problem error={error} />
      <Waves r={r} targets={data.targets ?? []} />

      {last?.checks && (
        <>
          <h2>Canary against control</h2>
          <ul className="keys">
            <li>
              <i className="swatch canary" /> Canary: released servers
            </li>
            <li>
              <i className="swatch control" /> Control, or the same servers before the rollout
            </li>
          </ul>
          <div className="multiples">
            {last.checks.map((c) => (
              <figure key={c.check + c.stratum}>
                <figcaption>
                  {c.check} <span className="count">{c.stratum}</span>
                </figcaption>
                <Chart points={series(evaluations, c)} unit={c.alpha === undefined ? 'ms' : 'percent'} against={c.against} />
              </figure>
            ))}
          </div>
          <h2>Last decision, with its numbers</h2>
          <Numbers checks={last.checks} />
        </>
      )}

      <div className="split">
        <div>
          <h2>Change</h2>
          <Diff text={data.diff} />
        </div>
        <RiskView risk={parse<Risk>(r.riskJson)} />
      </div>
      <h2>History</h2>
      <Timeline events={events} />
    </section>
  )
}

export function Actions({ r, done }: { r: Rollout; done: () => void }) {
  const act = (label: string, danger = false) => <Action key={label} label={label} method={label} body={{ id: r.id }} danger={danger} done={done} />
  return (
    <div className="actions">
      {r.state === 'AWAITING_APPROVAL' && act('Approve')}
      {r.state === 'RUNNING' && act('Pause')}
      {r.state === 'PAUSED' && act('Resume')}
      {['RUNNING', 'PAUSED', 'AWAITING_APPROVAL', 'PENDING'].includes(r.state) && act('Abort', true)}
    </div>
  )
}

function series(evaluations: (Evaluation & { t: number })[], c: CheckResult): Point[] {
  return evaluations.flatMap((e) => {
    const m = e.checks?.find((x) => x.check === c.check && x.stratum === c.stratum)
    return m && m.canary_n > 0 ? [{ t: e.t, canary: m.canary, control: m.control, failing: m.result === 'FAIL' }] : []
  })
}

export function Waves({ r, targets }: { r: RolloutDetail['rollout']; targets: Target[] }) {
  if (!r.waves) return null
  return (
    <ol className="waves">
      {Array.from({ length: r.waves }, (_, i) => i + 1).map((w) => {
        const t = targets.filter((x) => x.wave === w)
        const n = (s: string) => t.filter((x) => x.status === s).length
        const current = w === r.currentWave
        const bad = n('REVERTED') + n('LOST')
        return (
          <li key={w} className={current ? 'current' : w < (r.currentWave ?? 0) ? 'past' : ''} style={{ flexGrow: Math.sqrt(t.length) }}>
            <strong>Wave {w}</strong>
            <span>
              {t.length} {t.length === 1 ? 'server' : 'servers'}
            </span>
            <span>
              {current && r.wavePhase ? words(r.wavePhase) : n('WAITING') === t.length ? 'not released' : n('ROLLED_BACK') ? 'rolled back' : 'released'}
              {bad > 0 && `, ${bad} failed`}
            </span>
          </li>
        )
      })}
    </ol>
  )
}

function Numbers({ checks }: { checks: CheckResult[] }) {
  const rate = (c: CheckResult, v: number) => (c.alpha === undefined ? `${(v * 1000).toFixed(1)} ms` : `${(v * 100).toFixed(2)}%`)
  return (
    <div className="scroll">
      <table>
        <thead>
          <tr>
            <th>Check</th>
            <th>Stratum</th>
            <th>Result</th>
            <th className="num">Canary</th>
            <th className="num">Compared with</th>
            <th className="num">Requests</th>
            <th className="num">p / limit</th>
            <th>Why</th>
          </tr>
        </thead>
        <tbody>
          {checks.map((c) => (
            <tr key={c.check + c.stratum}>
              <td>{c.check}</td>
              <td>{c.stratum}</td>
              <td>
                <State value={c.result} />
              </td>
              <td className="num">{rate(c, c.canary)}</td>
              <td className="num">
                {rate(c, c.control)} {c.against}
              </td>
              <td className="num">
                {Math.round(c.canary_n)} / {Math.round(c.control_n)}
              </td>
              <td className="num">{c.alpha === undefined ? 'n/a' : `${c.p < 0.0001 ? '<0.0001' : c.p.toFixed(4)} / ${c.alpha.toFixed(4)}`}</td>
              <td>{c.reason}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

export function RiskView({ risk }: { risk?: Risk }) {
  if (!risk) return null
  return (
    <div>
      <h2>
        Risk {risk.score} of 100 <span className="count">{risk.profile}</span>
      </h2>
      <ul className="factors">
        {(risk.factors ?? []).map((f) => (
          <li key={f.name}>
            <span className="num">+{f.points}</span> {f.name}
          </li>
        ))}
        {risk.reviewer && !risk.reviewer.error && (
          <li>
            <span className="num">+{risk.reviewer.risk_delta}</span> {risk.reviewer.name}: {risk.reviewer.summary}
          </li>
        )}
      </ul>
      {risk.reviewer?.error && <p className="empty">The reviewer did not answer ({risk.reviewer.error}), so the plain score was used.</p>}
      {risk.reviewer?.concerns?.map((c) => (
        <p className="concern" key={c.path + c.why}>
          <code>{c.path}</code> {c.why}. Likely failure: {c.failure_mode}.
        </p>
      ))}
    </div>
  )
}

export function Timeline({ events }: { events: Event[] }) {
  return (
    <ol className="timeline">
      {events
        .filter((e) => e.kind !== 'evaluated')
        .map((e) => {
          const d = parse<{ wave?: number; reason?: string; note?: string }>(e.dataJson) ?? {}
          return (
            <li key={e.id}>
              <time>{time(e.createdAt)}</time>
              <span>
                <strong>{words(e.kind)}</strong>
                {d.wave ? `, wave ${d.wave}` : ''}
                {(d.note || d.reason) && `: ${d.note || d.reason}`}
              </span>
              <span className="count">{e.actor}</span>
            </li>
          )
        })}
    </ol>
  )
}
