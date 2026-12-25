// The hosted demo has no server. This answers the dashboard's calls from a
// recording of the real system, made by web/recorded/record.mjs. It never
// invents an answer: what was not recorded is an error that says so.
import file from '../recorded/recording.json'
import { ApiError, Demo, Event, Instance, KeySummary, Me, Rollout, RolloutDetail, Scenario, Version } from './api'

type KeyDetail = { summary: KeySummary; definitionJson: string; versions?: Version[] }
type Frame = {
  t: number
  summary: KeySummary
  instances: [number, string, string, number][] // online, assigned version, status, wave
  rollout: Rollout
  targets: [string, string][] // status, reason
  events: number
}
type Run = {
  id: string
  frames: Frame[]
  then?: { action: string; frames: Frame[] }
  events?: Event[]
  diff?: string
  targets?: { instanceId: string; stratum: string; wave: number }[]
  key: KeyDetail
}
type Recording = {
  recorded: string
  demo: Demo
  people: Record<string, Me>
  base: Record<string, { summary: KeySummary; instances: Instance[]; rollouts: Rollout[]; details: Record<string, RolloutDetail>; key: KeyDetail }>
  runs: Record<string, Run[]>
}
const rec = file as unknown as Recording

export const demo = rec.demo
export const recordedOn = new Date(rec.recorded)

/** Playbacks started in this tab, newest last. */
type Play = { run: Run; key: string; started: number; second: number; by: string }
let plays: Play[] = []

function frameOf(p: Play): Frame {
  const [frames, since] = p.second ? [p.run.then!.frames, p.second] : [p.run.frames, p.started]
  return frames.findLast((f) => f.t <= Date.now() - since) ?? frames[0]!
}
const latest = (key: string) => plays.findLast((p) => p.key === key)

function summaryOf(key: string): KeySummary {
  const p = latest(key)
  return p ? frameOf(p).summary : rec.base[key]!.summary
}

function detailOf(run: Run, f: Frame): RolloutDetail {
  return {
    rollout: f.rollout,
    diff: run.diff,
    events: run.events?.slice(0, f.events),
    targets: run.targets?.map((t, i) => ({ ...t, status: f.targets[i]?.[0] ?? '', reason: f.targets[i]?.[1] })),
  }
}

function canonical(content: object): string {
  const { revision: _, ...rest } = content as { revision?: number }
  return JSON.stringify(rest)
}

function missing(what: string): never {
  throw new ApiError('unimplemented', `${what} is not part of this recording. The full system runs on your machine with make dev.`)
}

const writes = ['Publish', 'Abort', 'Approve', 'Unfreeze', 'Pause', 'Resume', 'ReleaseQuarantine']
const publisherMay = ['Publish', 'Abort', 'Pause']

export function answer(method: string, body: object, token: string): unknown {
  const me = rec.people[token]
  if (!me) throw new ApiError('unauthenticated', 'unknown token')
  const b = body as { id?: string; env?: string; key?: string; limit?: number; content?: string; emergencyReason?: string }
  if (writes.includes(method) && me.role !== 'approver' && !publisherMay.includes(method)) throw new ApiError('permission_denied', `role ${me.role} may not do this`)
  switch (method) {
    case 'WhoAmI':
      return me
    case 'ListKeys':
      return { keys: Object.keys(rec.base).map(summaryOf) }
    case 'ListInstances': {
      if (!b.key) return { instances: Object.values(rec.base).flatMap((k) => k.instances) }
      const p = latest(b.key)
      const list = rec.base[b.key]!.instances
      if (!p) return { instances: list }
      const f = frameOf(p)
      return { instances: list.map((i, n) => ({ ...i, online: f.instances[n]![0] === 1, assignedDigest: f.instances[n]![1], targetStatus: f.instances[n]![2], wave: f.instances[n]![3] })) }
    }
    case 'ListRollouts': {
      const old = rec.base[b.key!]!
      const mine = plays.filter((p) => p.key === b.key).map((p) => frameOf(p).rollout)
      return { rollouts: [...mine.reverse(), ...old.rollouts.filter((r) => old.details[r.id])].slice(0, b.limit) }
    }
    case 'GetRollout': {
      const p = plays.findLast((x) => x.run.id === b.id)
      if (p) return detailOf(p.run, frameOf(p))
      for (const k of Object.values(rec.base)) if (k.details[b.id!]) return k.details[b.id!]
      // A link into a run that this tab has not played shows how it ended.
      const run = Object.values(rec.runs).flat().find((r) => r.id === b.id)
      return run ? detailOf(run, (run.then?.frames ?? run.frames).at(-1)!) : missing('This rollout')
    }
    case 'GetKey': {
      const p = latest(b.key!)
      return { ...(p ? p.run.key : rec.base[b.key!]!.key), summary: summaryOf(b.key!) }
    }
    case 'Publish': {
      const content = canonical(JSON.parse(atob(b.content!)))
      const s: Scenario = rec.demo.scenarios.find((x) => x.key === b.key && canonical(x.content) === content) ?? missing('This change')
      const runs = rec.runs[s.id]!
      const before = plays.filter((p) => runs.includes(p.run) && !p.second).length
      const run = runs[Math.min(before, runs.length - 1)]!
      plays = [...plays.filter((p) => p.run !== run), { run, key: s.key, started: Date.now(), second: 0, by: me.name }]
      return { rolloutId: run.id, digest: '', message: 'rollout queued' }
    }
    case 'Abort':
    case 'Approve':
    case 'Unfreeze': {
      const p = method === 'Unfreeze' ? latest(b.key!) : plays.findLast((x) => x.run.id === b.id)
      if (!p || p.second || p.run.then?.action !== method || frameOf(p) !== p.run.frames.at(-1)) return missing('This step')
      if (method === 'Approve' && p.by === me.name) throw new ApiError('failed_precondition', 'the publisher cannot approve their own change')
      p.second = Date.now()
      return {}
    }
  }
  return missing(method)
}
