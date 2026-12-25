import { useEffect, useState } from 'react'

import { getAnomalyRules, listAnomalies, setAnomalyStatus, type Anomaly, type AnomalyRules } from '../api/client'
import { formatMoney, roundDecimal } from '../format'
import type { Locale, MessageKey } from '../i18n'

type Props = {
  locale: Locale
  t: (key: MessageKey) => string
  permissions: readonly string[]
}

const views = ['open,acknowledged', 'resolved,dismissed'] as const

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

export function AnomaliesPage({ locale, t, permissions }: Props) {
  const canManage = permissions.includes('anomalies:manage')
  const [view, setView] = useState<(typeof views)[number]>(views[0])
  const [items, setItems] = useState<Anomaly[] | null>(null)
  const [rules, setRules] = useState<AnomalyRules | null>(null)
  const [notes, setNotes] = useState<Record<string, string>>({})
  const [notice, setNotice] = useState('')
  const [refresh, setRefresh] = useState(0)

  useEffect(() => {
    const controller = new AbortController()
    listAnomalies(view, controller.signal)
      .then((r) => setItems(r.anomalies))
      .catch((err: unknown) => controller.signal.aborted || setNotice(message(err)))
    getAnomalyRules(controller.signal)
      .then(setRules)
      .catch(() => undefined)
    return () => controller.abort()
  }, [view, refresh])

  const change = (a: Anomaly, status: Anomaly['status']) =>
    setAnomalyStatus(a.anomaly_id, status, notes[a.anomaly_id] ?? '')
      .then(() => {
        setNotice(t('done'))
        setRefresh((n) => n + 1)
      })
      .catch((err: unknown) => setNotice(message(err)))

  return (
    <section aria-labelledby="anomalies-title">
      <h2 id="anomalies-title">{t('anomalies')}</h2>
      <div className="toolbar">
        <select aria-label={t('status')} value={view} onChange={(e) => setView(e.target.value as (typeof views)[number])}>
          {views.map((v) => (
            <option key={v} value={v}>
              {v.replace(',', ', ')}
            </option>
          ))}
        </select>
        {notice && <span role="status">{notice}</span>}
      </div>
      {items?.length === 0 && <p>{t('noAnomalies')}</p>}
      {items && items.length > 0 && (
        <table>
          <thead>
            <tr>
              <th>{t('usageDate')}</th>
              <th>{t('severity')}</th>
              <th>{t('scope')}</th>
              <th className="num">{t('expected')}</th>
              <th className="num">{t('actual')}</th>
              <th className="num">{t('increase')}</th>
              <th>{t('drivers')}</th>
              <th>{t('status')}</th>
              {canManage && <th />}
            </tr>
          </thead>
          <tbody>
            {items.map((a) => (
              <tr key={a.anomaly_id} className={a.severity === 'critical' ? 'alert' : undefined}>
                <td>{a.usage_date}</td>
                <td>{a.severity}</td>
                <td>
                  {a.dimension === '' ? t('wholeTenant') : `${a.dimension} = ${a.value}`}
                  <span className="muted"> ({a.source === 'aws_cad' ? 'AWS Cost Anomaly Detection' : a.source_key})</span>
                </td>
                <td className="num">{formatMoney(a.expected, a.currency, locale)}</td>
                <td className="num">{formatMoney(a.actual, a.currency, locale)}</td>
                <td className="num">
                  +{formatMoney(a.impact, a.currency, locale)}
                  {a.impact_percent && <span className="muted"> (+{roundDecimal(a.impact_percent, 1)}%)</span>}
                </td>
                <td>
                  {a.contributors
                    .slice(0, 3)
                    .map((c) => `${c.value} +${roundDecimal(c.impact, 2)}`)
                    .join('; ')}
                </td>
                <td>
                  {a.status}
                  {a.status_note && <span className="muted"> — {a.status_note}</span>}
                </td>
                {canManage && (
                  <td>
                    <input
                      aria-label={`${t('note')} ${a.anomaly_id}`}
                      placeholder={t('note')}
                      value={notes[a.anomaly_id] ?? ''}
                      onChange={(e) => setNotes({ ...notes, [a.anomaly_id]: e.target.value })}
                    />{' '}
                    {a.status === 'open' && (
                      <button type="button" onClick={() => void change(a, 'acknowledged')}>
                        {t('acknowledge')}
                      </button>
                    )}{' '}
                    {(a.status === 'open' || a.status === 'acknowledged') && (
                      <>
                        <button type="button" onClick={() => void change(a, 'resolved')}>
                          {t('resolve')}
                        </button>{' '}
                        <button type="button" onClick={() => void change(a, 'dismissed')}>
                          {t('dismiss')}
                        </button>
                      </>
                    )}
                    {(a.status === 'resolved' || a.status === 'dismissed') && (
                      <button type="button" onClick={() => void change(a, 'open')}>
                        {t('reopen')}
                      </button>
                    )}
                  </td>
                )}
              </tr>
            ))}
          </tbody>
        </table>
      )}

      {rules && (
        <>
          <h3>{t('anomalyRules')}</h3>
          {rules.defaults && <p className="muted">{t('rulesDefault')}</p>}
          <table>
            <tbody>
              {rules.rules.map((r) => (
                <tr key={r.rule_id}>
                  <td>{r.rule_id}</td>
                  <td>{r.dimension === '' ? t('wholeTenant') : r.dimension}</td>
                  <td className="muted">
                    ≥ +{r.min_increase_percent}% · ≥ +{r.min_increase_amount} · {r.baseline_days}d · critical ≥ {r.critical_amount}
                    {!r.enabled && ' · off'}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
    </section>
  )
}
