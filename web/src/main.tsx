import { StrictMode, useEffect, useState } from 'react'
import { createRoot } from 'react-dom/client'
import '@fontsource-variable/schibsted-grotesk'
import { ApiError, KeySummary, Me, recorded, token, useLive } from './api'
import { Fleet } from './Fleet'
import { Mark } from './Harbour'
import { KeyView } from './KeyView'
import { Landing, repository } from './Landing'
import { Overview } from './Overview'
import { Problem } from './parts'
import { RolloutView } from './RolloutView'
import { SignIn } from './SignIn'
import './style.css'
import './public.css'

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
  const route = useRoute()
  const [, changed] = useState(0)
  useEffect(() => {
    scrollTo(0, 0) // returns a promise in new browsers, which is no cleanup
  }, [route.screen, route.first, route.rest])
  if (route.screen === '') return <Landing />
  if (route.screen === 'signin' || !token.get())
    return (
      <SignIn
        expired={false}
        done={() => {
          // A deep link opens the page it named.
          if (route.screen === 'signin') location.hash = '#/overview'
          changed((n) => n + 1)
        }}
      />
    )
  return <Dashboard route={route} />
}

function Notice() {
  const [on, set] = useState('')
  useEffect(() => {
    recorded?.then((r) => set(r.recordedOn.toLocaleDateString('en-GB', { day: 'numeric', month: 'long', year: 'numeric' })))
  }, [])
  return (
    <p className="notice">
      Recorded from a real run of the full system{on && ` on ${on}`}. <a href={repository}>Source and how to run it</a>
    </p>
  )
}

function Dashboard({ route }: { route: ReturnType<typeof useRoute> }) {
  const keys = useLive<{ keys?: KeySummary[] }>('ListKeys', {})
  const me = useLive<Me>('WhoAmI', {}).data
  if (keys.error instanceof ApiError && keys.error.code === 'unauthenticated') return <SignIn expired done={keys.refresh} />

  const list = keys.data?.keys ?? []
  const chosen = list.find((k) => k.env === route.first && k.key === route.rest)
  const rolloutKey = route.screen === 'rollout' ? list.find((k) => `${k.env}/${k.key}` === route.rest || k.activeRolloutId === route.first) : undefined
  const current = chosen ?? rolloutKey
  const path = current && `${current.env}/${current.key}`
  const tab = (screen: string) => (route.screen === screen ? 'page' : undefined)
  return (
    <>
      <nav>
        <a className="brand" href="#/">
          <Mark /> Tidegate
        </a>
        <a href="#/overview" aria-current={tab('overview')}>
          Overview
        </a>
        <label>
          <span className="sr">Config key</span>
          <select value={path ?? ''} onChange={(e) => (location.hash = `#/${route.screen === 'key' ? 'key' : 'fleet'}/${e.target.value}`)}>
            {!path && <option value="">Choose a key</option>}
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
            <a href={`#/fleet/${path}`} aria-current={tab('fleet')}>
              Fleet
            </a>
            <a href={`#/key/${path}`} aria-current={tab('key')}>
              Config
            </a>
            {current.activeRolloutId && (
              <a href={`#/rollout/${current.activeRolloutId}/${path}`} aria-current={tab('rollout')}>
                Active rollout
              </a>
            )}
          </>
        )}
        <div className="me">
          {me && (
            <span>
              {me.name} <span className="muted">{me.role}</span>
            </span>
          )}
          <button
            onClick={() => {
              token.clear()
              location.hash = '#/signin'
            }}
          >
            Sign out
          </button>
        </div>
      </nav>
      <main>
        <Problem error={keys.error} />
        {keys.data && list.length === 0 && <p className="empty">No config keys yet. Create one with tg key apply -f key.yaml.</p>}
        {route.screen === 'rollout' ? (
          <RolloutView id={route.first} />
        ) : route.screen === 'key' && current ? (
          <KeyView env={current.env} name={current.key} />
        ) : route.screen === 'fleet' && current ? (
          <Fleet key={path} k={current} keys={list} />
        ) : route.screen === 'overview' ? (
          <Overview keys={list} />
        ) : (
          keys.data && (
            <p className="empty">
              There is no such page. <a href="#/overview">Go to the overview</a>
            </p>
          )
        )}
      </main>
    </>
  )
}

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    {recorded && <Notice />}
    <App />
  </StrictMode>,
)
