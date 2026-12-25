import { Instance, KeySummary, Rollout, useLive, words } from './api'
import { look, tally } from './look'
import { State } from './parts'
import { Scenarios } from './Scenarios'

export function Overview({ keys }: { keys: KeySummary[] }) {
  const all = useLive<{ instances?: Instance[] }>('ListInstances', { env: '' }).data?.instances
  const online = all?.filter((i) => i.online).length
  const active = keys.filter((k) => k.activeRolloutId).length
  const frozen = keys.filter((k) => k.frozenReason).length
  return (
    <>
      <header className="head">
        <h1>Fleet overview</h1>
      </header>
      <dl className="totals">
        <div>
          <dt>Servers online</dt>
          <dd>{all ? `${online} of ${all.length}` : '…'}</dd>
        </div>
        <div>
          <dt>Config keys</dt>
          <dd>{keys.length}</dd>
        </div>
        <div className={active ? 'info' : ''}>
          <dt>Rollouts under way</dt>
          <dd>{active}</dd>
        </div>
        <div className={frozen ? 'warn' : ''}>
          <dt>Frozen keys</dt>
          <dd>{frozen}</dd>
        </div>
      </dl>
      <ul className="services">
        {keys.map((k) => (
          <Service key={`${k.env}/${k.key}`} k={k} />
        ))}
      </ul>
      <Scenarios keys={keys} />
    </>
  )
}

function Service({ k }: { k: KeySummary }) {
  const at = { env: k.env, key: k.key }
  const instances = useLive<{ instances?: Instance[] }>('ListInstances', at).data?.instances ?? []
  const last = useLive<{ rollouts?: Rollout[] }>('ListRollouts', { ...at, limit: 1 }).data?.rollouts?.[0]
  const counts = tally(instances)
  return (
    <li>
      <a href={`#/fleet/${k.env}/${k.key}`}>
        <h2>{k.key}</h2>
        <p className="muted">
          {k.env}, {k.owner}, {instances.length} servers
        </p>
        <ul className="mini" aria-hidden="true">
          {instances.map((i) => (
            <li key={i.id} className={look(i).className} />
          ))}
        </ul>
        <p className="now">
          {k.frozenReason ? (
            <State value="FROZEN" />
          ) : last ? (
            <>
              <State value={last.state} />
              {last.state === 'RUNNING' && last.currentWave ? <span className="muted">wave {last.currentWave} of {last.waves}, {words(last.wavePhase ?? '')}</span> : null}
              {counts.reverted > 0 && <span className="problem">{counts.reverted} went back</span>}
            </>
          ) : (
            <span className="muted">No rollouts yet</span>
          )}
        </p>
      </a>
    </li>
  )
}
