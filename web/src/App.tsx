import { useEffect, useState } from 'react'

import { ApiError, getMe, getVersion, loginURL, logout, type Me, type VersionInfo } from './api/client'
import { translate, type Locale, type MessageKey } from './i18n'
import { AdminPage } from './pages/AdminPage'
import { ExplorerPage } from './pages/ExplorerPage'
import { OverviewPage } from './pages/OverviewPage'

type Page = 'overview' | 'explorer' | 'admin'

type Session = { kind: 'loading' } | { kind: 'signed-in'; me: Me } | { kind: 'anonymous' } | { kind: 'error' }

function pageFromHash(): Page {
  switch (window.location.hash) {
    case '#/explorer':
      return 'explorer'
    case '#/admin':
      return 'admin'
    default:
      return 'overview'
  }
}

const adminPermissions = ['users:read', 'approvals:read', 'audit:read']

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
  }, [])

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
        {session.kind === 'anonymous' && (
          <p>
            {t('signInRequired')}{' '}
            <a className="button" href={loginURL(`/${window.location.hash}`)}>
              {t('signIn')}
            </a>
          </p>
        )}
        {session.kind === 'error' && <p role="alert">{t('apiUnavailable')}</p>}
        {session.kind === 'signed-in' && page === 'overview' && <OverviewPage locale={locale} t={t} canRun={canRun} />}
        {session.kind === 'signed-in' && page === 'explorer' && <ExplorerPage locale={locale} t={t} />}
        {session.kind === 'signed-in' && page === 'admin' && canAdmin && <AdminPage t={t} permissions={permissions} userID={session.me.user_id} />}
      </main>
      <footer className="muted">
        {t('apiVersion')}: {version ? <code>{version.version}</code> : '—'}
      </footer>
    </div>
  )
}
