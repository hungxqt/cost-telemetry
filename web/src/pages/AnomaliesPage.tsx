import { useEffect, useState } from 'react'

import { getAnomalyRules, listAnomalies, setAnomalyStatus, type Anomaly, type AnomalyRules } from '../api/client'
import { Icon } from '../components/Icon'
import { Badge, Card, EmptyState, Notice, PageHeader, Segmented, Stat, StatusBadge, statusLabel, toneOf, type T } from '../components/ui'
import { formatMoney, roundDecimal } from '../format'
import type { Locale } from '../i18n'

type Props = {
  locale: Locale
  t: T
  permissions: readonly string[]
}

type View = 'open,acknowledged' | 'resolved,dismissed'

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

export function AnomaliesPage({ locale, t, permissions }: Props) {
  const canManage = permissions.includes('anomalies:manage')
  const [view, setView] = useState<View>('open,acknowledged')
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

  const critical = items?.filter((a) => a.severity === 'critical').length ?? 0

  return (
    <section aria-labelledby="anomalies-title" className="page">
      <PageHeader
        id="anomalies-title"
        title={t('anomalies')}
        subtitle={t('subAnomalies')}
        actions={
          <Segmented<View>
            label={t('status')}
            value={view}
            onChange={setView}
            options={[
              { value: 'open,acknowledged', label: t('viewOpen') },
              { value: 'resolved,dismissed', label: t('viewClosed') },
            ]}
          />
        }
      />
      {notice && <Notice role="status">{notice}</Notice>}
      {items && items.length > 0 && (
        <div className="grid stats">
          <Stat icon="anomalies" label={view === 'open,acknowledged' ? t('viewOpen') : t('viewClosed')} value={items.length} />
          <Stat icon="alert" label={statusLabel(t, 'critical')} value={critical} />
        </div>
      )}
      {items?.length === 0 && (
        <Card>
          <EmptyState icon="check" title={t('noAnomalies')} />
        </Card>
      )}
      {items && items.length > 0 && (
        <div className="feed">
          {items.map((a) => (
            <article key={a.anomaly_id} className={`feed-item tone-${toneOf(a.severity)}`} aria-label={a.dimension === '' ? t('wholeTenant') : `${a.dimension} = ${a.value}`}>
              <div className="feed-head">
                <div>
                  <p className="feed-title">{a.dimension === '' ? t('wholeTenant') : `${a.dimension} = ${a.value}`}</p>
                  <div className="feed-meta">
                    <span>
                      <Icon name="calendar" size={14} />
                      {a.usage_date}
                    </span>
                    <span>{a.source === 'aws_cad' ? 'AWS Cost Anomaly Detection' : `${t('source')}: ${a.source_key}`}</span>
                    {a.provider && <span>{t(`prov_${a.provider}`)}</span>}
                    {a.duplicate_of && <span title={a.duplicate_of}>{t('duplicateOf')}</span>}
                  </div>
                </div>
                <div className="row">
                  <Badge tone={toneOf(a.severity)}>{statusLabel(t, a.severity)}</Badge>
                  <StatusBadge t={t} status={a.status} />
                </div>
              </div>
              <div className="feed-figures">
                <div className="figure">
                  <span className="figure-label">{t('expected')}</span>
                  <span className="figure-value">{formatMoney(a.expected, a.currency, locale)}</span>
                </div>
                <div className="figure">
                  <span className="figure-label">{t('actual')}</span>
                  <span className="figure-value">{formatMoney(a.actual, a.currency, locale)}</span>
                </div>
                <div className="figure">
                  <span className="figure-label">{t('increase')}</span>
                  <span className="figure-value up">
                    +{formatMoney(a.impact, a.currency, locale)}
                    {a.impact_percent && <span className="muted"> (+{roundDecimal(a.impact_percent, 1)}%)</span>}
                  </span>
                </div>
                {a.contributors.length > 0 && (
                  <div className="figure">
                    <span className="figure-label">{t('drivers')}</span>
                    <span className="chips">
                      {a.contributors.slice(0, 3).map((c) => (
                        <span key={`${c.dimension}/${c.value}`} className="chip">{`${c.value} +${roundDecimal(c.impact, 2)}`}</span>
                      ))}
                    </span>
                  </div>
                )}
              </div>
              {a.status_note && <p className="muted">{a.status_note}</p>}
              {canManage && (
                <div className="feed-foot">
                  <input
                    aria-label={`${t('note')} ${a.anomaly_id}`}
                    placeholder={t('note')}
                    value={notes[a.anomaly_id] ?? ''}
                    onChange={(e) => setNotes({ ...notes, [a.anomaly_id]: e.target.value })}
                  />
                  {a.status === 'open' && (
                    <button type="button" className="sm primary" onClick={() => void change(a, 'acknowledged')}>
                      {t('acknowledge')}
                    </button>
                  )}
                  {(a.status === 'open' || a.status === 'acknowledged') && (
                    <>
                      <button type="button" className="sm success" onClick={() => void change(a, 'resolved')}>
                        {t('resolve')}
                      </button>
                      <button type="button" className="sm ghost" onClick={() => void change(a, 'dismissed')}>
                        {t('dismiss')}
                      </button>
                    </>
                  )}
                  {(a.status === 'resolved' || a.status === 'dismissed') && (
                    <button type="button" className="sm" onClick={() => void change(a, 'open')}>
                      {t('reopen')}
                    </button>
                  )}
                </div>
              )}
            </article>
          ))}
        </div>
      )}

      {rules && (
        <Card icon="filter" title={t('anomalyRules')} subtitle={rules.defaults ? t('rulesDefault') : undefined} className="flush">
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>ID</th>
                  <th>{t('scope')}</th>
                  <th>{t('increase')}</th>
                  <th>{t('status')}</th>
                </tr>
              </thead>
              <tbody>
                {rules.rules.map((r) => (
                  <tr key={r.rule_id}>
                    <td className="mono">{r.rule_id}</td>
                    <td>{r.dimension === '' ? t('wholeTenant') : r.dimension}</td>
                    <td className="muted">
                      ≥ +{r.min_increase_percent}% · ≥ +{r.min_increase_amount} · {r.baseline_days}d · {statusLabel(t, 'critical')} ≥ {r.critical_amount}
                    </td>
                    <td>
                      <StatusBadge t={t} status={r.enabled ? 'active' : 'disabled'} />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      )}
    </section>
  )
}
