import { FormEvent, useEffect, useState } from 'react'
import { ApiError, call, Me, recorded, token, useDemo } from './api'
import { Harbour, Mark } from './Harbour'

export function SignIn({ expired, done }: { expired: boolean; done: () => void }) {
  const [value, setValue] = useState('')
  const [shown, setShown] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(expired ? 'Your token no longer works. Sign in again.' : '')
  const [healthy, setHealthy] = useState<boolean>()
  const demo = useDemo()
  useEffect(() => {
    if (recorded) return
    const ask = () =>
      fetch('/healthz').then(
        (r) => setHealthy(r.ok),
        () => setHealthy(false),
      )
    ask()
    const t = setInterval(ask, 5000)
    return () => clearInterval(t)
  }, [])

  const signIn = async (candidate: string) => {
    setBusy(true)
    setError('')
    try {
      await call<Me>('WhoAmI', {}, candidate)
      token.set(candidate)
      done()
    } catch (e) {
      setError(e instanceof ApiError && e.code === 'unauthenticated' ? 'No account has this token. Check that you copied all of it.' : 'The control plane does not answer. Try again in a moment.')
      setBusy(false)
    }
  }
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (value.trim()) signIn(value.trim())
    else setError('Enter your API token.')
  }

  return (
    <div className="signin">
      <main>
        <a className="brand" href="#/">
          <Mark /> Tidegate
        </a>
        <div className="box">
          <h1>Sign in</h1>
          <p className="muted">Watch rollouts, approve changes and stop bad ones.</p>
          <form onSubmit={submit} noValidate>
            <label htmlFor="token">API token</label>
            <div className="field">
              <input
                id="token"
                type={shown ? 'text' : 'password'}
                autoFocus
                autoComplete="current-password"
                spellCheck={false}
                value={value}
                aria-invalid={error !== ''}
                aria-describedby="token-help"
                onChange={(e) => (setValue(e.target.value), setError(''))}
              />
              <button type="button" onClick={() => setShown(!shown)} aria-label={shown ? 'Hide token' : 'Show token'}>
                {shown ? 'Hide' : 'Show'}
              </button>
            </div>
            {error && (
              <p className="problem" role="alert">
                {error}
              </p>
            )}
            <button className="primary" disabled={busy}>
              {busy ? 'Signing in…' : 'Sign in'}
            </button>
            <p id="token-help" className="muted small">
              {recorded
                ? 'Pick a demo account below. This site plays a recording and has no server.'
                : 'Whoever runs the control plane gives you a token. This tab forgets it when you close it.'}
            </p>
          </form>
          {demo && (
            <section className="accounts">
              <h2>Demo accounts</h2>
              {demo.accounts.map((a) => (
                <button key={a.label} disabled={busy} onClick={() => signIn(a.token)}>
                  <strong>{a.label}</strong>
                  <span>{a.detail}</span>
                </button>
              ))}
            </section>
          )}
        </div>
        {!recorded && (
          <p className={`health ${healthy === false ? 'down' : ''}`} role="status">
            <i aria-hidden="true" />
            {healthy === undefined ? 'Checking the control plane' : healthy ? `${location.host} is up` : `${location.host} is not healthy`}
          </p>
        )}
      </main>
      <aside aria-hidden="true">
        <p>Every change passes the gate, a few servers at a time.</p>
        <Harbour />
      </aside>
    </div>
  )
}
