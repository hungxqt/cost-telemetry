import { useEffect, useState } from 'react'

import { ApiError, getOverview, requestRun, type Metric, type Overview } from '../api/client'
import { BarChart } from '../components/BarChart'
import { addMonths, changePercent, formatMoney, monthOf, percentOf } from '../format'
import type { Locale, MessageKey } from '../i18n'

type Props = { locale: Locale; t: (key: MessageKey) => string; canRun: boolean }

// Each result remembers the month and metric it belongs to; a result for other
// inputs means the new request is still loading.
type Result = { key: string } & ({ kind: 'ready'; data: Overview } | { kind: 'empty' } | { kind: 'error'; message: string })

const metrics: Metric[] = ['billed_cost', 'effective_cost', 'list_cost']

export function OverviewPage({ locale, t, canRun }: Props) {
  const [month, setMonth] = useState(() => monthOf(new Date()))
  const [metric, setMetric] = useState<Metric>('billed_cost')
  const [result, setResult] = useState<Result | null>(null)
  const [notice, setNotice] = useState('')
  const state = result

  useEffect(() => {
    const controller = new AbortController()
    const key = `${month}|${metric}`
    getOverview(month, metric, controller.signal)
      .then((data) => setResult({ key, kind: 'ready', data }))
      .catch((err: unknown) => {
        if (controller.signal.aborted) return
        if (err instanceof ApiError && err.code === 'no_data') {
          setResult({ key, kind: 'empty' })
          return
        }
        setResult({ key, kind: 'error', message: err instanceof Error ? err.message : String(err) })
      })
    return () => controller.abort()
  }, [month, metric])

  const refresh = () => {
    requestRun()
      .then((r) => setNotice(t(r.created ? 'refreshQueued' : 'refreshPending')))
      .catch((err: unknown) => setNotice(err instanceof Error ? err.message : String(err)))
  }

  return (
    <section aria-labelledby="overview-title">
      <h2 id="overview-title">{t('navOverview')}</h2>
      <div className="toolbar">
        <label>
          {t('month')}{' '}
          <input type="month" value={month} onChange={(e) => e.target.value && setMonth(e.target.value)} />
        </label>
        <button type="button" onClick={() => setMonth(addMonths(month, -1))} aria-label="previous month">
          ‹
        </button>
        <button type="button" onClick={() => setMonth(addMonths(month, 1))} aria-label="next month">
          ›
        </button>
        <label>
          {t('metric')}{' '}
          <select value={metric} onChange={(e) => setMetric(e.target.value as Metric)}>
            {metrics.map((m) => (
              <option key={m} value={m}>
                {t(`metric_${m}`)}
              </option>
            ))}
          </select>
        </label>
        {canRun && (
          <button type="button" onClick={refresh}>
            {t('refreshData')}
          </button>
        )}
        {notice && <span role="status">{notice}</span>}
      </div>
      {(state === null || state.key !== `${month}|${metric}`) && <p>{t('loading')}</p>}
      {state?.key === `${month}|${metric}` && state.kind === 'empty' && <p>{t('noData')}</p>}
      {state?.key === `${month}|${metric}` && state.kind === 'error' && (
        <p role="alert">
          {t('error')}: {state.message}
        </p>
      )}
      {state?.key === `${month}|${metric}` && state.kind === 'ready' && <OverviewBody data={state.data} locale={locale} t={t} />}
    </section>
  )
}

function OverviewBody({ data, locale, t }: { data: Overview; locale: Locale; t: (key: MessageKey) => string }) {
  const money = (v: string) => formatMoney(v, data.currency, locale)
  const change = changePercent(data.month_to_date, data.previous_month_same_period)
  const label = (key: string) => (key === 'other' ? t('other') : key)
  return (
    <>
      <div className="cards">
        <div className="card">
          <div className="card-label">{t('monthToDate')}</div>
          <div className="card-value" data-testid="mtd">
            {money(data.month_to_date)}
          </div>
          {change && (
            <div className="card-note">
              {change} {t('vsPreviousSamePeriod')}
            </div>
          )}
        </div>
        <div className="card">
          <div className="card-label">{t('previousMonth')}</div>
          <div className="card-value">{money(data.previous_month)}</div>
        </div>
        <div className="card">
          <div className="card-label">{t('freshness')}</div>
          <div className="card-note">
            {t('dataThrough')}: {data.freshness.data_through_date ?? '—'}
          </div>
          <div className="card-note">
            {t('lastRun')}: {data.freshness.last_run_status ?? '—'} {data.freshness.last_run_at?.slice(0, 16).replace('T', ' ') ?? ''}
          </div>
          <div className="card-note">
            {t('lastSuccess')}: {data.freshness.last_success_at?.slice(0, 16).replace('T', ' ') ?? '—'}
          </div>
        </div>
      </div>
      <h3>{t('daily')}</h3>
      <BarChart
        ariaLabel={t('daily')}
        bars={data.daily.map((p) => ({ label: p.period.slice(8), value: p.amount, title: `${p.period}: ${money(p.amount)}` }))}
      />
      <div className="columns">
        <Ranking title={t('topServices')} items={data.top_services} money={money} label={label} />
        <Ranking title={t('topAccounts')} items={data.top_accounts} money={money} label={label} />
        <Ranking title={t('byChargeCategory')} items={data.by_charge_category} money={money} label={label} />
      </div>
      <h3>{t('reconciliation')}</h3>
      {data.reconciliation.length === 0 ? (
        <p>{t('noReconciliation')}</p>
      ) : (
        <table>
          <thead>
            <tr>
              <th>{t('period')}</th>
              <th>{t('reference')}</th>
              <th>{t('mart')}</th>
              <th>{t('difference')}</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {data.reconciliation.map((r) => (
              <tr key={`${r.source_id}-${r.billing_period}-${r.currency}`}>
                <td>{r.billing_period}</td>
                <td className="num">{formatMoney(r.reference_amount, r.currency, locale)}</td>
                <td className="num">{formatMoney(r.mart_amount, r.currency, locale)}</td>
                <td className="num">{r.difference_ratio ? `${percentOf(r.difference_ratio, 3)}%` : '—'}</td>
                <td>{r.within_tolerance ? t('withinTolerance') : t('outsideTolerance')}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  )
}

function Ranking({
  title,
  items,
  money,
  label,
}: {
  title: string
  items: Overview['top_services']
  money: (v: string) => string
  label: (key: string) => string
}) {
  return (
    <div>
      <h3>{title}</h3>
      <table>
        <tbody>
          {items.map((i) => (
            <tr key={i.key}>
              <td>
                {label(i.key)}
                {i.label ? <span className="muted"> {i.label}</span> : null}
              </td>
              <td className="num">{money(i.amount)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}
