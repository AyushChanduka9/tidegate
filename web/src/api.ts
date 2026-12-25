// The control plane speaks the Connect protocol, so a call is a JSON POST.
// Proto3 JSON leaves out default values and sends int64 as strings.
import { useCallback, useEffect, useRef, useState } from 'react'

export type KeySummary = {
  env: string
  key: string
  source?: string
  owner?: string
  stableDigest?: string
  frozenReason?: string
  outcomes?: string
  activeRolloutId?: string
}
export type Version = { digest: string; sizeBytes?: string; publishedBy: string; quarantined?: boolean; createdAt: string }
export type Instance = {
  id: string
  labels?: Record<string, string>
  online?: boolean
  assignedDigest?: string
  targetStatus?: string
  wave?: number
  stratum?: string
}
export type Rollout = {
  id: string
  env: string
  key: string
  fromDigest: string
  toDigest: string
  state: string
  profile?: string
  currentWave?: number
  waves?: number
  wavePhase?: string
  reason?: string
  publishedBy: string
  riskJson?: string
  createdAt: string
  phaseStarted?: string
  finishedAt?: string
  bakeMs?: string
}
export type Target = { instanceId: string; stratum: string; wave: number; status: string; reason?: string }
export type Event = { id: string; actor: string; kind: string; dataJson: string; createdAt: string }
export type RolloutDetail = { rollout: Rollout; targets?: Target[]; events?: Event[]; diff?: string }
export type Risk = {
  score: number
  profile: string
  factors: { name: string; points: number }[] | null
  reviewer?: {
    name: string
    risk_delta: number
    summary?: string
    error?: string
    concerns?: { path: string; why: string; failure_mode: string }[]
  }
}
export type CheckResult = {
  check: string
  stratum: string
  result: string
  reason?: string
  against: string
  canary: number
  control: number
  canary_n: number
  control_n: number
  p: number
  /** Set for ratio checks. The check fails when p is below it. */
  alpha?: number
}

const TOKEN = 'tidegate-token'
export const token = {
  get: () => sessionStorage.getItem(TOKEN) ?? '',
  set: (t: string) => sessionStorage.setItem(TOKEN, t),
  clear: () => sessionStorage.removeItem(TOKEN),
}

export class ApiError extends Error {
  constructor(
    readonly code: string,
    message: string,
  ) {
    super(message)
  }
}

export type Me = { name: string; role: string }
export type PublishResult = { digest: string; rolloutId?: string; message: string }
export type Scenario = { id: string; env: string; key: string; title: string; what: string; why: string; expect: string; content: object; emergency?: string }
export type Demo = { accounts: { label: string; detail: string; token: string }[]; scenarios: Scenario[] }

/** Set in the hosted demo, which plays a recording and has no server. */
export const recorded = import.meta.env.VITE_RECORDED ? import('./recorded') : undefined

let demo: Promise<Demo | undefined> | undefined
/** Scenarios and sign-ins of a demo installation. A real one has none. */
export function useDemo(): Demo | undefined {
  const [d, set] = useState<Demo>()
  useEffect(() => {
    demo ??= recorded?.then((r) => r.demo) ?? fetch('/demo.json').then((r) => (r.ok ? (r.json() as Promise<Demo>) : undefined))
    demo.then(set, () => (demo = undefined))
  }, [])
  return d
}

export async function call<T>(method: string, body: object = {}, as = token.get()): Promise<T> {
  if (recorded) return (await recorded).answer(method, body, as) as T
  const resp = await fetch(`/tidegate.v1.AdminService/${method}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${as}` },
    body: JSON.stringify(body),
  })
  const data = await resp.json().catch(() => ({}))
  if (!resp.ok) throw new ApiError(data.code ?? 'unknown', data.message ?? `The control plane answered ${resp.status}.`)
  return data as T
}

/** Polls a call every second and keeps the last good answer while one fails. */
export function useLive<T>(method: string, body: object | null): { data?: T; error?: ApiError | Error; refresh: () => void } {
  const [state, setState] = useState<{ for: string; data?: T; error?: Error }>({ for: '' })
  const key = body ? method + JSON.stringify(body) : ''
  const latest = useRef(key)
  latest.current = key
  const load = useCallback(async () => {
    if (!key) return
    try {
      const data = await call<T>(method, JSON.parse(key.slice(method.length)))
      if (latest.current === key) setState({ for: key, data })
    } catch (e) {
      if (latest.current === key) setState((s) => ({ for: key, data: s.for === key ? s.data : undefined, error: e as Error }))
    }
  }, [key, method])
  useEffect(() => {
    let stop = false
    let timer = 0
    const loop = async () => {
      if (!document.hidden) await load()
      if (!stop) timer = window.setTimeout(loop, 1000)
    }
    loop()
    return () => {
      stop = true
      clearTimeout(timer)
    }
  }, [load])
  return state.for === key ? { data: state.data, error: state.error, refresh: load } : { refresh: load }
}

export const short = (digest?: string) => (digest ? digest.slice(0, 10) : 'none')
export const time = (t?: string) => (t ? new Date(t).toLocaleTimeString() : '')
export const parse = <T,>(json?: string): T | undefined => (json ? (JSON.parse(json) as T) : undefined)
export const words = (s: string) => s.toLowerCase().replaceAll('_', ' ')
