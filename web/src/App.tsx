import { useEffect, useState } from 'react'

import { getVersion, type VersionInfo } from './api/client'
import { translate, type Locale } from './i18n'

type State =
  | { kind: 'loading' }
  | { kind: 'ready'; info: VersionInfo }
  | { kind: 'error' }

export function App() {
  const [locale, setLocale] = useState<Locale>('vi')
  const [state, setState] = useState<State>({ kind: 'loading' })
  const t = (key: Parameters<typeof translate>[1]) => translate(locale, key)

  useEffect(() => {
    const controller = new AbortController()
    getVersion(controller.signal)
      .then((info) => setState({ kind: 'ready', info }))
      .catch((err: unknown) => {
        if (!controller.signal.aborted) {
          console.error(err)
          setState({ kind: 'error' })
        }
      })
    return () => controller.abort()
  }, [])

  return (
    <main lang={locale}>
      <h1>{t('title')}</h1>
      <p>
        {t('apiVersion')}:{' '}
        {state.kind === 'loading' && t('loading')}
        {state.kind === 'ready' && <code>{state.info.version}</code>}
        {state.kind === 'error' && t('apiUnavailable')}
      </p>
      <button type="button" onClick={() => setLocale(locale === 'vi' ? 'en' : 'vi')}>
        {t('switchLanguage')}
      </button>
    </main>
  )
}
