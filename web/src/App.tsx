import { useEffect, useState } from 'react'

import { ApiError, breakglassLogin, getMe, getVersion, loginURL, logout, type Me, type VersionInfo } from './api/client'
import { translate, type Locale, type MessageKey } from './i18n'
import { AdminPage } from './pages/AdminPage'
import { AnomaliesPage } from './pages/AnomaliesPage'
import { AssistantPage } from './pages/AssistantPage'
import { BudgetsPage } from './pages/BudgetsPage'
import { ChargebackPage } from './pages/ChargebackPage'
import { ExplorerPage } from './pages/ExplorerPage'
import { OptimizationPage } from './pages/OptimizationPage'
import { OverviewPage } from './pages/OverviewPage'
import { ReportsPage } from './pages/ReportsPage'
import { TicketsPage } from './pages/TicketsPage'

type Page = 'overview' | 'explorer' | 'budgets' | 'anomalies' | 'optimization' | 'chargeback' | 'reports' | 'tickets' | 'assistant' | 'admin' | 'breakglass'

type Session = { kind: 'loading' } | { kind: 'signed-in'; me: Me } | { kind: 'anonymous' } | { kind: 'error' }

function pageFromHash(): Page {
  switch (window.location.hash) {
    case '#/explorer':
      return 'explorer'
    case '#/admin':
      return 'admin'
    case '#/budgets':
      return 'budgets'
    case '#/anomalies':
      return 'anomalies'
    case '#/optimization':
      return 'optimization'
    case '#/chargeback':
      return 'chargeback'
    case '#/reports':
      return 'reports'
    case '#/tickets':
      return 'tickets'
    case '#/assistant':
      return 'assistant'
    case '#/breakglass':
      return 'breakglass'
    default:
      return 'overview'
  }
}

const adminPermissions = ['users:read', 'approvals:read', 'audit:read', 'notifications:manage']

export function App() {
  const [locale, setLocale] = useState<Locale>('vi')
  const [page, setPage] = useState<Page>(pageFromHash)
  const [session, setSession] = useState<Session>({ kind: 'loading' })
  const [version, setVersion] = useState<VersionInfo | null>(null)
  const [loginError] = useState(() => new URLSearchParams(window.location.search).get('login_error'))
  const t = (key: MessageKey) => translate(locale, key)

  useEffect(() => {
    const onHash = () => setPage(pageFromHash())
    window.addEventListener('hashchange', onHash)
    return () => window.removeEventListener('hashchange', onHash)
  }, [])

  const [signIns, setSignIns] = useState(0)
  useEffect(() => {
    const controller = new AbortController()
    getVersion(controller.signal)
      .then(setVersion)
      .catch(() => undefined)
    getMe(controller.signal)
      .then((me) => setSession({ kind: 'signed-in', me }))
      .catch((err: unknown) => {
        if (controller.signal.aborted) return
        if (err instanceof ApiError && err.status === 401) {
          setSession({ kind: 'anonymous' })
          return
        }
        console.error(err)
        setSession({ kind: 'error' })
      })
    return () => controller.abort()
  }, [signIns])

  const permissions = session.kind === 'signed-in' ? session.me.permissions : []
  const canRun = permissions.includes('ingest:run')
  const canAdmin = permissions.some((p) => adminPermissions.includes(p))
  const signOut = () => {
    logout()
      .catch(() => undefined)
      .finally(() => setSession({ kind: 'anonymous' }))
  }

  return (
    <div lang={locale} className="app">
      <header>
        <h1>{t('title')}</h1>
        {session.kind === 'signed-in' && (
          <nav>
            <a href="#/" aria-current={page === 'overview' ? 'page' : undefined}>
              {t('navOverview')}
            </a>
            <a href="#/explorer" aria-current={page === 'explorer' ? 'page' : undefined}>
              {t('navExplorer')}
            </a>
            {permissions.includes('budgets:read') && (
              <a href="#/budgets" aria-current={page === 'budgets' ? 'page' : undefined}>
                {t('navBudgets')}
              </a>
            )}
            {permissions.includes('anomalies:read') && (
              <a href="#/anomalies" aria-current={page === 'anomalies' ? 'page' : undefined}>
                {t('navAnomalies')}
              </a>
            )}
            {permissions.includes('findings:read') && (
              <a href="#/optimization" aria-current={page === 'optimization' ? 'page' : undefined}>
                {t('navOptimization')}
              </a>
            )}
            {permissions.includes('chargeback:read') && (
              <a href="#/chargeback" aria-current={page === 'chargeback' ? 'page' : undefined}>
                {t('navChargeback')}
              </a>
            )}
            {permissions.includes('reports:read') && (
              <a href="#/reports" aria-current={page === 'reports' ? 'page' : undefined}>
                {t('navReports')}
              </a>
            )}
            {permissions.includes('tickets:read') && (
              <a href="#/tickets" aria-current={page === 'tickets' ? 'page' : undefined}>
                {t('navTickets')}
              </a>
            )}
            {permissions.includes('assistant:use') && (
              <a href="#/assistant" aria-current={page === 'assistant' ? 'page' : undefined}>
                {t('navAssistant')}
              </a>
            )}
            {canAdmin && (
              <a href="#/admin" aria-current={page === 'admin' ? 'page' : undefined}>
                {t('navAdmin')}
              </a>
            )}
          </nav>
        )}
        <span className="spacer" />
        {session.kind === 'signed-in' && (
          <span className="muted">
            {session.me.email ?? session.me.subject} · {session.me.tenant_id}
          </span>
        )}
        {session.kind === 'signed-in' && session.me.user_id && (
          <button type="button" onClick={signOut}>
            {t('signOut')}
          </button>
        )}
        <button type="button" onClick={() => setLocale(locale === 'vi' ? 'en' : 'vi')}>
          {t('switchLanguage')}
        </button>
      </header>
      <main>
        {loginError && session.kind !== 'signed-in' && (
          <p role="alert">
            {t('loginFailed')} ({loginError})
          </p>
        )}
        {session.kind === 'loading' && <p>{t('loading')}</p>}
        {session.kind === 'anonymous' && page !== 'breakglass' && (
          <p>
            {t('signInRequired')}{' '}
            <a className="button" href={loginURL(`/${window.location.hash}`)}>
              {t('signIn')}
            </a>
          </p>
        )}
        {session.kind === 'anonymous' && page === 'breakglass' && (
          <Breakglass
            t={t}
            onSignedIn={() => {
              window.location.hash = '#/'
              setSignIns((n) => n + 1)
            }}
          />
        )}
        {session.kind === 'error' && <p role="alert">{t('apiUnavailable')}</p>}
        {session.kind === 'signed-in' && page === 'overview' && <OverviewPage locale={locale} t={t} canRun={canRun} />}
        {session.kind === 'signed-in' && page === 'explorer' && <ExplorerPage locale={locale} t={t} />}
        {session.kind === 'signed-in' && page === 'budgets' && (
          <BudgetsPage locale={locale} t={t} permissions={permissions} userID={session.me.user_id} />
        )}
        {session.kind === 'signed-in' && page === 'anomalies' && <AnomaliesPage locale={locale} t={t} permissions={permissions} />}
        {session.kind === 'signed-in' && page === 'optimization' && (
          <OptimizationPage locale={locale} t={t} permissions={permissions} userID={session.me.user_id} />
        )}
        {session.kind === 'signed-in' && page === 'chargeback' && <ChargebackPage locale={locale} t={t} permissions={permissions} />}
        {session.kind === 'signed-in' && page === 'reports' && <ReportsPage locale={locale} t={t} permissions={permissions} />}
        {session.kind === 'signed-in' && page === 'tickets' && (
          <TicketsPage locale={locale} t={t} permissions={permissions} userID={session.me.user_id} />
        )}
        {session.kind === 'signed-in' && page === 'assistant' && <AssistantPage t={t} />}
        {session.kind === 'signed-in' && page === 'admin' && canAdmin && <AdminPage t={t} permissions={permissions} userID={session.me.user_id} />}
      </main>
      <footer className="muted">
        {t('apiVersion')}: {version ? <code>{version.version}</code> : '—'}
      </footer>
    </div>
  )
}

// Breakglass is the emergency sign-in form at #/breakglass (ADR-0008).
function Breakglass({ t, onSignedIn }: { t: (key: MessageKey) => string; onSignedIn: () => void }) {
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [failed, setFailed] = useState(false)
  return (
    <form
      aria-labelledby="breakglass-title"
      onSubmit={(e) => {
        e.preventDefault()
        setFailed(false)
        breakglassLogin(email, password, code)
          .then(onSignedIn)
          .catch(() => setFailed(true))
      }}
    >
      <h2 id="breakglass-title">{t('breakglassTitle')}</h2>
      <p className="muted">{t('breakglassHint')}</p>
      {failed && <p role="alert">{t('loginFailed')}</p>}
      <div className="toolbar">
        <input type="email" required autoComplete="username" aria-label={t('email')} placeholder={t('email')} value={email} onChange={(e) => setEmail(e.target.value)} />
        <input
          type="password"
          required
          autoComplete="current-password"
          aria-label={t('password')}
          placeholder={t('password')}
          value={password}
          onChange={(e) => setPassword(e.target.value)}
        />
        <input
          required
          inputMode="numeric"
          autoComplete="one-time-code"
          pattern="[0-9]{6}"
          aria-label={t('totpCode')}
          placeholder={t('totpCode')}
          value={code}
          onChange={(e) => setCode(e.target.value)}
        />
        <button type="submit">{t('signIn')}</button>
      </div>
    </form>
  )
}