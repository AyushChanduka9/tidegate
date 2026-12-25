// Runs every demo scenario on the real system and writes what the dashboard
// would have been told, second by second. The hosted demo plays that back.
// Needs `make dev`; run it with `make record`.
import { readFile, writeFile } from 'node:fs/promises'

const url = process.env.TIDEGATE_URL ?? 'http://localhost:8080'
const out = new URL('./recording.json', import.meta.url)
const demo = await (await fetch(`${url}/demo.json`)).json()
const [approver, second] = demo.accounts.map((a) => a.token)

async function call(method, body, token = approver) {
  const r = await fetch(`${url}/tidegate.v1.AdminService/${method}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` },
    body: JSON.stringify(body),
  })
  const data = await r.json()
  if (!r.ok) throw new Error(`${method}: ${data.message}`)
  return data
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const ended = ['COMPLETED', 'ROLLED_BACK', 'REJECTED', 'ABORTED', 'SUPERSEDED']

// What differs from frame to frame. Labels, the diff and the like do not.
async function look(at, id) {
  const [{ keys }, { instances }, d] = await Promise.all([call('ListKeys', {}), call('ListInstances', at), call('GetRollout', { id })])
  return {
    summary: keys.find((k) => k.key === at.key),
    instances: instances.map((i) => [i.online ? 1 : 0, i.assignedDigest, i.targetStatus ?? '', i.wave ?? 0]),
    rollout: d.rollout,
    targets: (d.targets ?? []).map((t) => [t.status, t.reason ?? '']),
    detail: d,
  }
}

async function film(at, id, stop) {
  const frames = []
  const began = Date.now()
  let last = ''
  let detail
  for (;;) {
    const { detail: d, ...f } = await look(at, id)
    detail = d
    f.events = (d.events ?? []).length
    const text = JSON.stringify(f)
    if (text !== last) frames.push({ t: Date.now() - began, ...f })
    last = text
    if (stop(f)) return { frames, detail }
    if (Date.now() - began > 240_000) throw new Error(`${at.key}: rollout ${id} is still ${f.rollout.state}`)
    await sleep(500)
  }
}
// The dashboard is worth watching until every server is back on its version.
const settled = (f) => ended.includes(f.rollout.state) && !f.summary.activeRolloutId && f.instances.every((i) => i[1] === f.summary.stableDigest)

async function run(s) {
  const at = { env: s.env, key: s.key }
  const content = Buffer.from(JSON.stringify({ ...s.content, revision: Math.floor(Date.now() / 1000) })).toString('base64')
  const { rolloutId, message } = await call('Publish', { ...at, content, emergencyReason: s.emergency })
  if (!rolloutId) throw new Error(`${s.id}: ${message}`)
  let part = await film(at, rolloutId, (f) => settled(f) || ['PAUSED', 'AWAITING_APPROVAL'].includes(f.rollout.state))
  const result = { id: rolloutId, frames: part.frames }
  const state = part.frames.at(-1).rollout.state
  if (state !== s.expect) throw new Error(`${s.id} ended as ${state}, not ${s.expect}`)
  const next = { PAUSED: ['Abort', approver], AWAITING_APPROVAL: ['Approve', second] }[state]
  if (next) {
    await call(next[0], { id: rolloutId, reason: 'recorded for the demo' }, next[1])
    part = await film(at, rolloutId, settled)
    result.then = { action: next[0], frames: part.frames }
  } else if (part.frames.at(-1).summary.frozenReason) {
    await call('Unfreeze', { ...at, reason: 'recorded for the demo' })
    part = await film(at, rolloutId, (f) => !f.summary.frozenReason)
    result.then = { action: 'Unfreeze', frames: part.frames }
  }
  const { events, targets, diff } = part.detail
  Object.assign(result, { events, diff, targets: targets?.map(({ instanceId, stratum, wave }) => ({ instanceId, stratum, wave })), key: await call('GetKey', at) })
  console.log(`${s.id}: ${state}, ${result.frames.length} frames`)
  return result
}

const { keys } = await call('ListKeys', {})
if (keys.some((k) => k.activeRolloutId || k.frozenReason)) throw new Error('finish running rollouts and unfreeze keys before recording')
const base = {}
for (const k of keys) {
  const at = { env: k.env, key: k.key }
  const { rollouts } = await call('ListRollouts', { ...at, limit: 25 })
  base[k.key] = {
    summary: k,
    instances: (await call('ListInstances', at)).instances,
    rollouts: rollouts ?? [],
    details: rollouts?.length ? { [rollouts[0].id]: await call('GetRollout', { id: rollouts[0].id }) } : {},
    key: await call('GetKey', at),
  }
}
const people = {}
for (const a of demo.accounts) people[a.token] = await call('WhoAmI', {}, a.token)

// One lane per key: a key runs one rollout at a time. Harmful scenarios come
// before safe ones, so that every recording starts from the same version.
const runs = {}
await Promise.all(
  keys.map(async (k) => {
    const mine = demo.scenarios.filter((s) => s.key === k.key)
    for (const s of mine) {
      runs[s.id] = [await run(s)]
      if (s.id === 'oversized-file') runs[s.id].push(await run(s)) // twice freezes the key
      await sleep(3000)
    }
  }),
)
await writeFile(out, JSON.stringify({ recorded: new Date().toISOString(), demo, people, base, runs }))
