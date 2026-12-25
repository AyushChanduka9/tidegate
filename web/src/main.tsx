import { StrictMode, useEffect, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { ApiError, KeySummary, token, useLive } from './api'
import { Fleet } from './Fleet'
import { KeyView } from './KeyView'
import { Problem } from './parts'
import { RolloutView } from './RolloutView'
import './style.css'

function useRoute() {
  const [hash, setHash] = useState(location.hash)
  useEffect(() => {
    const f = () => setHash(location.hash)
    addEventListener('hashchange', f)
    return () => removeEventListener('hashchange', f)
  }, [])
  const [screen = '', first = '', ...rest] = hash.replace(/^#\//, '').split('/')
  return { screen, first, rest: rest.join('/') }
}

function App() {
  const [, signedIn] = useState(0)
  const keys = useLive<{ keys?: KeySummary[] }>('ListKeys', {})
  const route = useRoute()
  if (keys.error instanceof ApiError && keys.error.code === 'unauthenticated')
    return (
      <SignIn
        failed={token.get() !== ''}
        done={() => {
          signedIn((n) => n + 1)
          keys.refresh()
        }}
      />
    )

  const list = keys.data?.keys ?? []
  const chosen = list.find((k) => k.env === route.first && k.key === route.rest)
  const rolloutKey = route.screen === 'rollout' ? list.find((k) => `${k.env}/${k.key}` === route.rest || k.activeRolloutId === route.first) : undefined
  const current = chosen ?? rolloutKey ?? list[0]
  const path = current && `${current.env}/${current.key}`
  return (
    <>
      <nav>
        <a className="brand" href="#/">
          <img src="/icon.svg" alt="" width="22" height="22" /> Tidegate
        </a>
        <label>
          <span className="sr">Config key</span>
          <select value={path ?? ''} onChange={(e) => (location.hash = `#/${route.screen === 'key' ? 'key' : 'fleet'}/${e.target.value}`)}>
            {list.map((k) => (
              <option key={`${k.env}/${k.key}`} value={`${k.env}/${k.key}`}>
                {k.env} / {k.key}
                {k.frozenReason ? ' (frozen)' : ''}
              </option>
            ))}
          </select>
        </label>
        {current && (
          <>
            <a href={`#/fleet/${path}`} aria-current={['', 'fleet'].includes(route.screen) ? 'page' : undefined}>
              Fleet
            </a>
            <a href={`#/key/${path}`} aria-current={route.screen === 'key' ? 'page' : undefined}>
              Key
            </a>
            {current.activeRolloutId && (
              <a href={`#/rollout/${current.activeRolloutId}/${path}`} aria-current={route.screen === 'rollout' ? 'page' : undefined}>
                Active rollout
              </a>
            )}
          </>
        )}
      </nav>
      <main>
        <Problem error={keys.error} />
        {keys.data && !current && <p className="empty">No config keys yet. Create one with tg key apply -f key.yaml.</p>}
        {route.screen === 'rollout' ? (
          <RolloutView id={route.first} />
        ) : !current ? null : route.screen === 'key' ? (
          <KeyView env={current.env} name={current.key} />
        ) : (
          <Fleet k={current} />
        )}
      </main>
    </>
  )
}

function SignIn({ failed, done }: { failed: boolean; done: () => void }) {
  const [value, setValue] = useState('')
  return (
    <form
      className="signin"
      onSubmit={(e) => {
        e.preventDefault()
        token.set(value.trim())
        done()
      }}
    >
      <h1>Tidegate</h1>
      <label>
        API token
        <input type="password" autoFocus value={value} onChange={(e) => setValue(e.target.value)} />
      </label>
      {failed && (
        <p className="problem" role="alert">
          That token is not known to this control plane.
        </p>
      )}
      <button className="primary">Sign in</button>
      <p className="count">It is kept until you close this tab.</p>
    </form>
  )
}

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App />
  </StrictMode>,
)
