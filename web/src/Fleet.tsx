import { Instance, KeySummary, Rollout, short, useLive, words } from './api'
import { Problem, State } from './parts'

type Look = { name: string; className: string; glyph: string }

const looks = {
  stable: { name: 'Stable version', className: 'stable', glyph: '' },
  next: { name: 'New version', className: 'next', glyph: '●' },
  trial: { name: 'New version, on trial', className: 'trial', glyph: '◌' },
  reverted: { name: 'Went back by itself', className: 'reverted', glyph: '↩' },
  lost: { name: 'Not responding', className: 'lost', glyph: '?' },
} satisfies Record<string, Look>

function look(i: Instance): Look {
  switch (i.targetStatus) {
    case 'REVERTED':
      return looks.reverted
    case 'LOST':
      return looks.lost
    case 'APPLIED':
      return looks.next
    case 'ASSIGNED':
      return looks.trial
  }
  return i.online ? looks.stable : looks.lost
}

export function Fleet({ k }: { k: KeySummary }) {
  const { data, error } = useLive<{ instances?: Instance[] }>('ListInstances', { env: k.env, key: k.key })
  const list = useLive<{ rollouts?: Rollout[] }>('ListRollouts', { env: k.env, key: k.key, limit: 1 }).data?.rollouts
  const last = list?.[0]
  const instances = data?.instances ?? []
  const strata = Map.groupBy(instances, (i) => i.stratum ?? 'all')
  const used = new Set(instances.map(look))

  return (
    <section>
      <header className="head">
        <h1>{k.key}</h1>
        {last && (
          <a className="summary" href={`#/rollout/${last.id}/${k.env}/${k.key}`}>
            <State value={last.state} /> <u>Rollout {last.id}</u>
            {last.state === 'RUNNING' && `, wave ${last.currentWave} of ${last.waves}, ${words(last.wavePhase ?? '')}`}
          </a>
        )}
      </header>
      {last?.reason && <p className="reason">{last.reason}</p>}
      <Problem error={error} />
      {data && instances.length === 0 && (
        <p className="empty">No servers receive this key yet. Start an agent whose labels match the key's selector.</p>
      )}
      <ul className="legend">
        {Object.values(looks).map((l) => (
          <li key={l.name} className={used.has(l) ? '' : 'unused'}>
            <span className={`cell ${l.className}`} aria-hidden="true">
              {l.glyph}
            </span>
            {l.name}
          </li>
        ))}
      </ul>
      {[...strata].sort().map(([name, members]) => (
        <div className="stratum" key={name}>
          <h2>
            {name} <span className="count">{members.length} servers</span>
          </h2>
          <ul className="grid">
            {members.map((i) => {
              const l = look(i)
              const text = `${i.id}: ${l.name.toLowerCase()}, assigned ${short(i.assignedDigest)}${i.wave ? `, wave ${i.wave}` : ''}`
              return (
                <li key={i.id} className={`cell ${l.className}`} title={text} aria-label={text}>
                  {l.glyph}
                </li>
              )
            })}
          </ul>
        </div>
      ))}
    </section>
  )
}
