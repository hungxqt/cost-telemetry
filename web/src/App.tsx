import { useEffect, useState } from 'react'

import { ApiError, getMe, getVersion, type Me, type VersionInfo } from './api/client'
import { translate, type Locale, type MessageKey } from './i18n'
import { ExplorerPage } from './pages/ExplorerPage'
import { OverviewPage } from './pages/OverviewPage'

type Page = 'overview' | 'explorer'

type Session = { kind: 'loading' } | { kind: 'signed-in'; me: Me } | { kind: 'anonymous' } | { kind: 'error' }

function pageFromHash(): Page {
  return window.location.hash === '#/explorer' ? 'explorer' : 'overview'
}

export function App() {
  const [locale, setLocale] = useState<Locale>('vi')
  const [page, setPage] = useState<Page>(pageFromHash)
  const [session, setSession] = useState<Session>({ kind: 'loading' })
  const [version, setVersion] = useState<VersionInfo | null>(null)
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

  const canRun = session.kind === 'signed-in' && session.me.permissions.includes('ingest:run')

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
          </nav>
        )}
        <span className="spacer" />
        {session.kind === 'signed-in' && <span className="muted">{session.me.tenant_id}</span>}
        <button type="button" onClick={() => setLocale(locale === 'vi' ? 'en' : 'vi')}>
          {t('switchLanguage')}
        </button>
      </header>
      <main>
        {session.kind === 'loading' && <p>{t('loading')}</p>}
        {session.kind === 'anonymous' && <p role="alert">{t('signInRequired')}</p>}
        {session.kind === 'error' && <p role="alert">{t('apiUnavailable')}</p>}
        {session.kind === 'signed-in' && page === 'overview' && <OverviewPage locale={locale} t={t} canRun={canRun} />}
        {session.kind === 'signed-in' && page === 'explorer' && <ExplorerPage locale={locale} t={t} />}
      </main>
      <footer className="muted">
        {t('apiVersion')}: {version ? <code>{version.version}</code> : '—'}
      </footer>
    </div>
  )
}
