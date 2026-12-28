import { useEffect, useState } from 'react'

import { ApiError, breakglassLogin, getMe, getVersion, loginURL, logout, type Me, type VersionInfo } from './api/client'
import { Icon, Logo, type IconName } from './components/Icon'
import { Field, Loading, Menu, Notice, Segmented, type MenuEntry, type T } from './components/ui'
import { initials } from './format'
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
import { SourcesPage } from './pages/SourcesPage'
import { TicketsPage } from './pages/TicketsPage'

type Page = 'overview' | 'explorer' | 'budgets' | 'anomalies' | 'optimization' | 'chargeback' | 'reports' | 'tickets' | 'assistant' | 'sources' | 'admin' | 'breakglass'
type Theme = 'light' | 'dark'

type Session = { kind: 'loading' } | { kind: 'signed-in'; me: Me } | { kind: 'anonymous' } | { kind: 'error' }

const pages: readonly Page[] = ['overview', 'explorer', 'budgets', 'anomalies', 'optimization', 'chargeback', 'reports', 'tickets', 'assistant', 'sources', 'admin', 'breakglass']

function pageFromHash(): Page {
  const name = window.location.hash.replace(/^#\/?/, '')
  return pages.find((p) => p === name) ?? 'overview'
}

const adminPermissions = ['users:read', 'approvals:read', 'audit:read', 'notifications:manage']

type NavItem = { page: Page; href: string; label: MessageKey; icon: IconName; visible: (permissions: readonly string[]) => boolean }
type NavGroup = { label: MessageKey; items: readonly NavItem[] }

const always = () => true
const has = (p: string) => (permissions: readonly string[]) => permissions.includes(p)

const navigation: readonly NavGroup[] = [
  {
    label: 'navGroupAnalyze',
    items: [
      { page: 'overview', href: '#/', label: 'navOverview', icon: 'overview', visible: always },
      { page: 'explorer', href: '#/explorer', label: 'navExplorer', icon: 'explorer', visible: always },
      { page: 'anomalies', href: '#/anomalies', label: 'navAnomalies', icon: 'anomalies', visible: has('anomalies:read') },
    ],
  },
  {
    label: 'navGroupPlan',
    items: [
      { page: 'budgets', href: '#/budgets', label: 'navBudgets', icon: 'budgets', visible: has('budgets:read') },
      { page: 'optimization', href: '#/optimization', label: 'navOptimization', icon: 'optimization', visible: has('findings:read') },
    ],
  },
  {
    label: 'navGroupFinance',
    items: [
      { page: 'chargeback', href: '#/chargeback', label: 'navChargeback', icon: 'chargeback', visible: has('chargeback:read') },
      { page: 'reports', href: '#/reports', label: 'navReports', icon: 'reports', visible: has('reports:read') },
    ],
  },
  {
    label: 'navGroupOperate',
    items: [
      { page: 'tickets', href: '#/tickets', label: 'navTickets', icon: 'tickets', visible: has('tickets:read') },
      { page: 'assistant', href: '#/assistant', label: 'navAssistant', icon: 'assistant', visible: has('assistant:use') },
    ],
  },
  {
    label: 'navGroupSystem',
    items: [
      { page: 'sources', href: '#/sources', label: 'navSources', icon: 'cloud', visible: has('cost:read') },
      { page: 'admin', href: '#/admin', label: 'navAdmin', icon: 'admin', visible: (p) => p.some((x) => adminPermissions.includes(x)) },
    ],
  },
]

const themeKey = 'ct-theme'

function initialTheme(): Theme {
  try {
    const stored = window.localStorage.getItem(themeKey)
    if (stored === 'light' || stored === 'dark') return stored
  } catch {
    // Storage can be disabled; fall back to the system preference.
  }
  return typeof window.matchMedia === 'function' && window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
}

export function App() {
  const [locale, setLocale] = useState<Locale>('vi')
  const [theme, setTheme] = useState<Theme>(initialTheme)
  const [page, setPage] = useState<Page>(pageFromHash)
  const [navOpen, setNavOpen] = useState(false)
  const [session, setSession] = useState<Session>({ kind: 'loading' })
  const [version, setVersion] = useState<VersionInfo | null>(null)
  const [loginError] = useState(() => new URLSearchParams(window.location.search).get('login_error'))
  const t: T = (key) => translate(locale, key)

  useEffect(() => {
    const onHash = () => {
      setPage(pageFromHash())
      setNavOpen(false)
    }
    window.addEventListener('hashchange', onHash)
    return () => window.removeEventListener('hashchange', onHash)
  }, [])

  useEffect(() => {
    document.documentElement.dataset.theme = theme
  }, [theme])

  useEffect(() => {
    document.documentElement.lang = locale
  }, [locale])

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

  const toggleTheme = () => {
    const next: Theme = theme === 'dark' ? 'light' : 'dark'
    setTheme(next)
    try {
      window.localStorage.setItem(themeKey, next)
    } catch {
      // The choice then lasts for this page load only.
    }
  }

  const permissions = session.kind === 'signed-in' ? session.me.permissions : []
  const canRun = permissions.includes('ingest:run')
  const canAdmin = permissions.some((p) => adminPermissions.includes(p))
  const signOut = () => {
    logout()
      .catch(() => undefined)
      .finally(() => setSession({ kind: 'anonymous' }))
  }

  const languageSwitch = (
    <Segmented<Locale>
      label={t('language')}
      value={locale}
      onChange={setLocale}
      options={[
        { value: 'vi', label: 'VI', ariaLabel: 'Tiếng Việt' },
        { value: 'en', label: 'EN', ariaLabel: 'English' },
      ]}
    />
  )
  const themeButton = (
    <button type="button" className="icon-btn ghost" aria-label={theme === 'dark' ? t('themeToLight') : t('themeToDark')} onClick={toggleTheme}>
      <Icon name={theme === 'dark' ? 'sun' : 'moon'} />
    </button>
  )
  const versionText = (
    <>
      {t('apiVersion')}: {version ? <code>{version.version}</code> : '—'}
    </>
  )

  if (session.kind === 'loading') {
    return (
      <div lang={locale} className="auth">
        <main className="auth-main">
          <Loading label={t('loading')} />
        </main>
      </div>
    )
  }

  if (session.kind !== 'signed-in') {
    return (
      <div lang={locale} className="auth">
        <header className="auth-top">
          <Brand t={t} />
          <span className="spacer" />
          {languageSwitch}
          {themeButton}
        </header>
        <main className="auth-main">
          <div className="auth-card">
            {loginError && (
              <Notice tone="danger" role="alert">
                {t('loginFailed')} ({loginError})
              </Notice>
            )}

            {session.kind === 'error' && (
              <Notice tone="danger" role="alert">
                {t('apiUnavailable')}
              </Notice>
            )}
            {session.kind === 'anonymous' && page !== 'breakglass' && <Welcome t={t} />}
            {session.kind === 'anonymous' && page === 'breakglass' && (
              <Breakglass
                t={t}
                onSignedIn={() => {
                  window.location.hash = '#/'
                  setSignIns((n) => n + 1)
                }}
              />
            )}
          </div>
        </main>
        <footer className="auth-foot">{versionText}</footer>
      </div>
    )
  }

  const me = session.me
  const name = me.display_name || me.email || me.subject
  const accountItems: MenuEntry[] = [
    {
      kind: 'header',
      content: (
        <>
          <strong>{me.email ?? me.subject}</strong>
          <span className="muted">
            {t('tenant')}: {me.tenant_id} · {me.permissions.length} {t('permissionsCount')}
          </span>
        </>
      ),
    },
  ]
  if (me.user_id) {
    accountItems.push({ kind: 'separator' }, { label: t('signOut'), icon: 'logout', danger: true, onSelect: signOut })
  }

  return (
    <div lang={locale} className="shell" data-nav={navOpen ? 'open' : 'closed'}>
      <aside className="sidebar" id="sidebar">
        <a className="brand" href="#/">
          <Logo size={34} />
          <div>
            <h1>{t('title')}</h1>
            <small>{t('tagline')}</small>
          </div>
        </a>
        <nav aria-label={t('mainNav')}>
          {navigation.map((group) => {
            const items = group.items.filter((i) => i.visible(permissions))
            if (items.length === 0) return null
            return (
              <div key={group.label} className="nav-group">
                <p className="nav-group-label">{t(group.label)}</p>
                <ul>
                  {items.map((item) => (
                    <li key={item.page}>
                      <a className="nav-link" href={item.href} aria-current={page === item.page ? 'page' : undefined}>
                        <Icon name={item.icon} />
                        {t(item.label)}
                      </a>
                    </li>
                  ))}
                </ul>
              </div>
            )
          })}
        </nav>
        <div className="sidebar-foot">{versionText}</div>
      </aside>
      <button type="button" className="scrim" aria-label={t('closeMenu')} tabIndex={-1} onClick={() => setNavOpen(false)} />
      <div className="workspace">
        <header className="topbar">
          <button
            type="button"
            className="icon-btn ghost nav-toggle"
            aria-label={navOpen ? t('closeMenu') : t('openMenu')}
            aria-expanded={navOpen}
            aria-controls="sidebar"
            onClick={() => setNavOpen(!navOpen)}
          >
            <Icon name={navOpen ? 'close' : 'menu'} />
          </button>
          <span className="tenant-chip">
            <Icon name="building" size={16} />
            {t('tenant')} <strong>{me.tenant_id}</strong>
          </span>
          <span className="spacer" />
          {languageSwitch}
          {themeButton}
          <Menu
            label={t('accountMenu')}
            className="ghost user-trigger"
            items={accountItems}
            trigger={
              <>
                <span className="avatar" aria-hidden="true">
                  {initials(me.email ?? name)}
                </span>
                <span className="user-name">{name}</span>
                <Icon name="chevronDown" size={16} />
              </>
            }
          />
        </header>
        <main className="content">
          {page === 'overview' && <OverviewPage locale={locale} t={t} canRun={canRun} />}
          {page === 'explorer' && <ExplorerPage locale={locale} t={t} />}
          {page === 'budgets' && <BudgetsPage locale={locale} t={t} permissions={permissions} userID={me.user_id} />}
          {page === 'anomalies' && <AnomaliesPage locale={locale} t={t} permissions={permissions} />}
          {page === 'optimization' && <OptimizationPage locale={locale} t={t} permissions={permissions} userID={me.user_id} />}
          {page === 'chargeback' && <ChargebackPage locale={locale} t={t} permissions={permissions} />}
          {page === 'reports' && <ReportsPage locale={locale} t={t} permissions={permissions} />}
          {page === 'tickets' && <TicketsPage locale={locale} t={t} permissions={permissions} userID={me.user_id} />}
          {page === 'assistant' && <AssistantPage t={t} />}
          {page === 'sources' && <SourcesPage locale={locale} t={t} permissions={permissions} />}
          {page === 'admin' && canAdmin && <AdminPage locale={locale} t={t} permissions={permissions} userID={me.user_id} />}
        </main>
      </div>
    </div>
  )
}

function Brand({ t }: { t: T }) {
  return (
    <div className="brand">
      <Logo size={34} />
      <div>
        <h1>{t('title')}</h1>
        <small>{t('tagline')}</small>
      </div>
    </div>
  )
}

function Welcome({ t }: { t: T }) {
  return (
    <>
      <div>
        <h2>{t('welcomeTitle')}</h2>
        <p className="lead">{t('welcomeLead')}</p>
      </div>
      <ul className="auth-features">
        <li>
          <Icon name="check" />
          {t('welcomeF1')}
        </li>
        <li>
          <Icon name="check" />
          {t('welcomeF2')}
        </li>
        <li>
          <Icon name="check" />
          {t('welcomeF3')}
        </li>
      </ul>
      <p className="muted">{t('signInRequired')}</p>
      <a className="btn primary" href={loginURL(`/${window.location.hash}`)}>
        {t('signIn')}
      </a>
    </>
  )
}

// Breakglass is the emergency sign-in form at #/breakglass (ADR-0008).
function Breakglass({ t, onSignedIn }: { t: T; onSignedIn: () => void }) {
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
      <div>
        <h2 id="breakglass-title">{t('breakglassTitle')}</h2>
        <p className="muted">{t('breakglassHint')}</p>
      </div>
      {failed && (
        <Notice tone="danger" role="alert">
          {t('loginFailed')}
        </Notice>
      )}
      <Field label={t('email')}>
        <input type="email" required autoComplete="username" value={email} onChange={(e) => setEmail(e.target.value)} />
      </Field>
      <Field label={t('password')}>
        <input type="password" required autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} />
      </Field>
      <Field label={t('totpCode')}>
        <input required inputMode="numeric" autoComplete="one-time-code" pattern="[0-9]{6}" value={code} onChange={(e) => setCode(e.target.value)} />
      </Field>
      <button type="submit" className="btn primary">
        {t('signIn')}
      </button>
    </form>
  )
}
