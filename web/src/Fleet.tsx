import { useState } from 'react'
import { Instance, KeySummary, Rollout, RolloutDetail, short, useLive, words } from './api'
import { look, looks, tally } from './look'
import { Problem, State } from './parts'
import { Actions, Timeline, Waves } from './RolloutView'
import { Scenarios, useScenarioOf } from './Scenarios'

export function Fleet({ k, keys }: { k: KeySummary; keys: KeySummary[] }) {
  const at = { env: k.env, key: k.key }
  const { data, error } = useLive<{ instances?: Instance[] }>('ListInstances', at)
  const last = useLive<{ rollouts?: Rollout[] }>('ListRollouts', { ...at, limit: 1 }).data?.rollouts?.[0]
  const { data: detail, refresh } = useLive<RolloutDetail>('GetRollout', last ? { id: last.id } : null)
  const scenario = useScenarioOf(last?.id)
  const [by, setBy] = useState('stratum')
  const [chosen, setChosen] = useState('')
  const instances = data?.instances ?? []
  const counts = tally(instances)
  // Labels that differ between these servers are worth grouping by.
  const labels = [...new Set(instances.flatMap((i) => Object.keys(i.labels ?? {})))].filter((l) => new Set(instances.map((i) => i.labels?.[l])).size > 1).sort()
  const groups = Map.groupBy(instances, (i) => (by === 'stratum' ? (i.stratum ?? 'all') : `${by}=${i.labels?.[by] ?? '(none)'}`))
  const one = instances.find((i) => i.id === chosen)
  const rolloutLink = last && `#/rollout/${last.id}/${k.env}/${k.key}`

  return (
    <section>
      <header className="head">
        <h1>{k.key}</h1>
        {last && (
          <a className="summary" href={rolloutLink}>
            <State value={last.state} /> <u>Rollout {last.id}</u>
          </a>
        )}
        {last && <Actions r={last} done={refresh} />}
      </header>
      {k.frozenReason && (
        <p className="frozen">
          <span>
            <strong>Frozen:</strong> {k.frozenReason}. New versions are recorded, not rolled out.
          </span>
          <a href={`#/key/${k.env}/${k.key}`}>Unfreeze on the Config page</a>
        </p>
      )}
      {scenario && (
        <div className="playing">
          <h2>{scenario.title}</h2>
          <p>
            {scenario.what} {scenario.why}
          </p>
        </div>
      )}
      {last?.reason && last.state !== 'COMPLETED' && <p className="reason">{last.reason}</p>}
      <Problem error={error} />
      {detail && <Waves r={detail.rollout} targets={detail.targets ?? []} />}
      {data && instances.length === 0 && <p className="empty">No servers receive this key yet. Start an agent whose labels match the key's selector.</p>}

      {data && (
        <>
          <div className="fleet">
            <div>
              <div className="tools">
                <ul className="legend">
                  {Object.values(looks).map((l) => (
                    <li key={l.name} className={counts[l.className] ? '' : 'unused'}>
                      <span className={`cell ${l.className}`} aria-hidden="true">
                        {l.glyph}
                      </span>
                      {l.name} <b>{counts[l.className]}</b>
                    </li>
                  ))}
                </ul>
                <label>
                  Group by{' '}
                  <select value={by} onChange={(e) => setBy(e.target.value)}>
                    <option value="stratum">what the judge compares</option>
                    {labels.map((l) => (
                      <option key={l}>{l}</option>
                    ))}
                  </select>
                </label>
              </div>
              {[...groups].sort().map(([name, members]) => {
                const changed = members.filter((i) => ['APPLIED', 'ASSIGNED', 'REVERTED'].includes(i.targetStatus ?? '')).length
                return (
                  <div className="stratum" key={name}>
                    <h2>
                      {name} <span className="count">{changed ? `${changed} of ${members.length} servers got the change` : `${members.length} servers`}</span>
                    </h2>
                    <ul className="grid">
                      {members.map((i) => {
                        const l = look(i)
                        const text = `${i.id}: ${l.name.toLowerCase()}${i.wave ? `, wave ${i.wave}` : ''}`
                        return (
                          <li key={i.id}>
                            <button className={`cell ${l.className}`} title={text} aria-label={text} aria-pressed={i.id === chosen} onClick={() => setChosen(i.id === chosen ? '' : i.id)}>
                              {l.glyph || i.id.split('-').at(-1)}
                            </button>
                          </li>
                        )
                      })}
                    </ul>
                  </div>
                )
              })}
            </div>
            <aside>
              {one && (
                <div className="server">
                  <h2>{one.id}</h2>
                  <dl>
                    <dt>State</dt>
                    <dd>{look(one).name}</dd>
                    <dt>Assigned version</dt>
                    <dd>
                      <code>{short(one.assignedDigest)}</code>
                    </dd>
                    {one.wave ? (
                      <>
                        <dt>Wave</dt>
                        <dd>{one.wave}</dd>
                      </>
                    ) : null}
                    {Object.entries(one.labels ?? {})
                      .sort()
                      .map(([l, v]) => [<dt key={l}>{words(l)}</dt>, <dd key={l + v}>{v}</dd>])}
                  </dl>
                </div>
              )}
              {detail && (
                <>
                  <h2>Latest rollout, step by step</h2>
                  <Timeline events={detail.events ?? []} />
                  <p>
                    <a href={rolloutLink}>Charts, change and risk</a>
                  </p>
                </>
              )}
            </aside>
          </div>
          <Scenarios keys={keys} only={k.key} />
        </>
      )}
    </section>
  )
}
