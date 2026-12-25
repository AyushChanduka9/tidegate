import { KeySummary, parse, Risk, Rollout, RolloutDetail, short, time, useLive, Version } from './api'
import { Action, Diff, Problem, State } from './parts'
import { RiskView } from './RolloutView'

export function KeyView({ env, name }: { env: string; name: string }) {
  const at = { env, key: name }
  const { data, error, refresh } = useLive<{ summary: KeySummary; definitionJson: string; versions?: Version[] }>('GetKey', at)
  const rollouts = useLive<{ rollouts?: Rollout[] }>('ListRollouts', { ...at, limit: 25 }).data?.rollouts ?? []
  const newest = useLive<RolloutDetail>('GetRollout', rollouts[0] ? { id: rollouts[0].id } : null).data
  if (!data) return error ? <Problem error={error} /> : <p className="empty">Loading {name}…</p>
  const s = data.summary
  return (
    <section>
      <header className="head">
        <h1>{s.key}</h1>
        <span className="count">
          {s.env}, written by {s.source === 'machine' ? 'a generator' : 'people'}
          {s.owner && `, owned by ${s.owner}`}
        </span>
      </header>
      <Problem error={error} />
      {s.frozenReason && (
        <div className="frozen">
          <p>
            <strong>This key is frozen:</strong> {s.frozenReason}. New versions are recorded but not rolled out.
          </p>
          <Action label="Unfreeze" method="Unfreeze" body={at} done={refresh} />
        </div>
      )}
      <h2>Rollouts</h2>
      {rollouts.length === 0 ? (
        <p className="empty">No rollouts yet. Publish a version with tg publish {s.key} FILE.</p>
      ) : (
        <div className="scroll">
          <table>
            <thead>
              <tr>
                <th>Rollout</th>
                <th>Started</th>
                <th>Version</th>
                <th>State</th>
                <th>Profile</th>
                <th>Reason</th>
              </tr>
            </thead>
            <tbody>
              {rollouts.map((r) => (
                <tr key={r.id}>
                  <td>
                    <a href={`#/rollout/${r.id}/${env}/${name}`}>{r.id}</a>
                  </td>
                  <td>{time(r.createdAt)}</td>
                  <td>
                    <code>{short(r.toDigest)}</code>
                  </td>
                  <td>
                    <State value={r.state} />
                  </td>
                  <td>{r.profile}</td>
                  <td>{r.reason}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {newest && (
        <div className="split">
          <div>
            <h2>Newest change</h2>
            <Diff text={newest.diff} />
          </div>
          <RiskView risk={parse<Risk>(newest.rollout.riskJson)} />
        </div>
      )}
      <h2>Versions</h2>
      <div className="scroll">
        <table>
          <thead>
            <tr>
              <th>Version</th>
              <th>Published</th>
              <th>By</th>
              <th className="num">Bytes</th>
              <th>Status</th>
            </tr>
          </thead>
          <tbody>
            {(data.versions ?? []).map((v) => (
              <tr key={v.digest}>
                <td>
                  <code>{short(v.digest)}</code>
                </td>
                <td>{time(v.createdAt)}</td>
                <td>{v.publishedBy}</td>
                <td className="num">{v.sizeBytes}</td>
                <td>
                  {v.digest === s.stableDigest && 'Stable'}
                  {v.quarantined && (
                    <>
                      Quarantined <Action label="Release" method="ReleaseQuarantine" body={{ ...at, digest: v.digest }} done={refresh} />
                    </>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  )
}
