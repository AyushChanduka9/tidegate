import { useState } from 'react'
import { call, words } from './api'

const tone: Record<string, [string, string]> = {
  COMPLETED: ['good', '✓'],
  RUNNING: ['info', '▸'],
  VALIDATING: ['info', '▸'],
  PENDING: ['quiet', '…'],
  AWAITING_APPROVAL: ['warning', '!'],
  PAUSED: ['warning', '❙❙'],
  ROLLING_BACK: ['critical', '↩'],
  ROLLED_BACK: ['critical', '↩'],
  FROZEN: ['warning', '❄'],
  REJECTED: ['critical', '✕'],
  PASS: ['good', '✓'],
  FAIL: ['critical', '✕'],
  INCONCLUSIVE: ['warning', '?'],
  SHARED_DAMAGE: ['critical', '✕'],
}

export function State({ value }: { value: string }) {
  const [cls, icon] = tone[value] ?? ['quiet', '–']
  return (
    <span className={`state ${cls}`}>
      <span aria-hidden="true">{icon}</span> {words(value)}
    </span>
  )
}

export function Problem({ error }: { error?: Error }) {
  return error ? (
    <p className="problem" role="alert">
      {error.message}
    </p>
  ) : null
}

/** A button that needs a reason first, because it ends up in the audit log. */
export function Action({ label, method, body, danger, done }: { label: string; method: string; body: object; danger?: boolean; done: () => void }) {
  const [open, setOpen] = useState(false)
  const [reason, setReason] = useState('')
  const [error, setError] = useState<Error>()
  const [busy, setBusy] = useState(false)
  if (!open)
    return (
      <button className={danger ? 'danger' : ''} onClick={() => setOpen(true)}>
        {label}
      </button>
    )
  return (
    <form
      className="action"
      onSubmit={async (e) => {
        e.preventDefault()
        setBusy(true)
        try {
          await call(method, { ...body, reason })
          setOpen(false)
          setReason('')
          setError(undefined)
          done()
        } catch (err) {
          setError(err as Error)
        }
        setBusy(false)
      }}
    >
      <label>
        Reason
        <input autoFocus required value={reason} onChange={(e) => setReason(e.target.value)} />
      </label>
      <button className={danger ? 'danger' : 'primary'} disabled={busy}>
        {label}
      </button>
      <button type="button" onClick={() => setOpen(false)}>
        Cancel
      </button>
      <Problem error={error} />
    </form>
  )
}

export function Diff({ text }: { text?: string }) {
  if (!text) return <p className="empty">No difference in content.</p>
  const cls = (l: string) => (l.startsWith('+') ? 'add' : l.startsWith('-') ? 'del' : l.startsWith('@') ? 'at' : '')
  return (
    <pre className="diff">
      {text.trimEnd().split('\n').map((l, i) => (
        <span key={i} className={cls(l)}>
          {l + '\n'}
        </span>
      ))}
    </pre>
  )
}
