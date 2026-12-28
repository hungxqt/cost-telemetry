import { useEffect, useState } from 'react'

import {
  ApiError,
  getConverted,
  getOverview,
  listRateSets,
  requestRun,
  type Conversion,
  type Metric,
  type Overview,
  type ProviderName,
  type RateSet,
} from '../api/client'
import { BarChart } from '../components/BarChart'
import { Icon } from '../components/Icon'
import { Badge, Card, EmptyState, Field, Loading, MonthStepper, Notice, PageHeader, Segmented, ShareBar, Stat, StatusBadge, type T } from '../components/ui'
import { changePercent, divideDecimal, formatMoney, monthOf, percentOf, sharePercent, shortDateTime } from '../format'
import { isMessageKey, type Locale } from '../i18n'

type Props = { locale: Locale; t: T; canRun: boolean }

// Each result remembers the month and metric it belongs to; a result for other
// inputs means the new request is still loading.
type Result = { key: string } & ({ kind: 'ready'; data: Overview } | { kind: 'empty' } | { kind: 'error'; message: string })

const metrics: Metric[] = ['billed_cost', 'effective_cost', 'list_cost']
const providers: ('' | ProviderName)[] = ['', 'aws', 'azure', 'gcp']

export function OverviewPage({ locale, t, canRun }: Props) {
  const [month, setMonth] = useState(() => monthOf(new Date()))
  const [metric, setMetric] = useState<Metric>('billed_cost')
  const [provider, setProvider] = useState<'' | ProviderName>('')
  const [currency, setCurrency] = useState('')
  const [currencies, setCurrencies] = useState<string[]>([])
  const [result, setResult] = useState<Result | null>(null)
  const [notice, setNotice] = useState('')
  const key = `${month}|${metric}|${provider}|${currency}`
  const state = result?.key === key ? result : null

  useEffect(() => {
    const controller = new AbortController()
    const k = `${month}|${metric}|${provider}|${currency}`
    getOverview(month, metric, controller.signal, provider, currency)
      .then((data) => {
        setCurrencies(data.currencies)
        setResult({ key: k, kind: 'ready', data })
      })
      .catch((err: unknown) => {
        if (controller.signal.aborted) return
        if (err instanceof ApiError && err.code === 'no_data') {
          setResult({ key: k, kind: 'empty' })
          return
        }
        setResult({ key: k, kind: 'error', message: err instanceof Error ? err.message : String(err) })
      })
    return () => controller.abort()
  }, [month, metric, provider, currency])

  const refresh = () => {
    requestRun()
      .then((r) => setNotice(t(r.created ? 'refreshQueued' : 'refreshPending')))
      .catch((err: unknown) => setNotice(err instanceof Error ? err.message : String(err)))
  }

  return (
    <section aria-labelledby="overview-title" className="page">
      <PageHeader
        id="overview-title"
        title={t('navOverview')}
        subtitle={t('subOverview')}
        actions={
          canRun && (
            <button type="button" className="primary" onClick={refresh}>
              <Icon name="refresh" />
              {t('refreshData')}
            </button>
          )
        }
      />
      <div className="filter-bar">
        <MonthStepper
          t={t}
          label={t('month')}
          value={month}
          onChange={(m) => {
            setMonth(m)
            setCurrency('')
          }}
        />
        <Field label={t('metric')}>
          <select value={metric} onChange={(e) => setMetric(e.target.value as Metric)}>
            {metrics.map((m) => (
              <option key={m} value={m}>
                {t(`metric_${m}`)}
              </option>
            ))}
          </select>
        </Field>
        <Segmented
          label={t('provider')}
          value={provider}
          onChange={(p) => {
            setProvider(p)
            setCurrency('')
          }}
          options={providers.map((p) => ({ value: p, label: p ? t(`prov_${p}`) : t('providerAll') }))}
        />
        {currencies.length > 1 && (
          <Field label={t('currency')}>
            <select value={currency || currencies[0]} onChange={(e) => setCurrency(e.target.value === currencies[0] ? '' : e.target.value)}>
              {currencies.map((c) => (
                <option key={c} value={c}>
                  {c}
                </option>
              ))}
            </select>
          </Field>
        )}
      </div>
      {notice && <Notice role="status">{notice}</Notice>}
      {state === null && <Loading label={t('loading')} />}
      {state?.kind === 'empty' && (
        <Card>
          <EmptyState icon="explorer" title={t('noData')} />
        </Card>
      )}
      {state?.kind === 'error' && (
        <Notice tone="danger" role="alert">
          {t('error')}: {state.message}
        </Notice>
      )}
      {state?.kind === 'ready' && <OverviewBody data={state.data} locale={locale} t={t} />}
    </section>
  )
}

function OverviewBody({ data, locale, t }: { data: Overview; locale: Locale; t: T }) {
  const money = (v: string) => formatMoney(v, data.currency, locale)
  const change = changePercent(data.month_to_date, data.previous_month_same_period)
  const label = (key: string) => (key === 'other' ? t('other') : key)
  const providerLabel = (key: string) => {
    const k = `prov_${key}`
    return isMessageKey(k) ? t(k) : label(key)
  }
  const categoryLabel = (key: string) => (key === '' ? t('unclassified') : label(key))
  const days = data.daily.length
  const status = data.freshness.last_run_status
  return (
    <>
      <div className="grid stats">
        <Stat
          hero
          icon="sparkle"
          label={t('monthToDate')}
          testId="mtd"
          value={money(data.month_to_date)}
          footer={
            change && (
              <span className={change.startsWith('-') ? 'delta down' : 'delta up'}>
                <Icon name={change.startsWith('-') ? 'arrowDown' : 'arrowUp'} size={14} />
                {change} {t('vsPreviousSamePeriod')}
              </span>
            )
          }
        />
        <Stat icon="calendar" label={t('previousMonth')} value={money(data.previous_month)} />
        <Stat
          icon="layers"
          label={t('dailyAverage')}
          value={days > 0 ? money(divideDecimal(data.month_to_date, days, 2)) : '—'}
          footer={days > 0 && `${days} ${t('daysWithData')}`}
        />
        <Stat
          icon="clock"
          label={t('freshness')}
          value={<span className="small">{data.freshness.data_through_date ?? '—'}</span>}
          footer={
            <>
              <span>
                {t('lastRun')}: {status ? <StatusBadge t={t} status={status} /> : '—'}
              </span>
              <span>
                {t('lastSuccess')}: {shortDateTime(data.freshness.last_success_at, locale)}
              </span>
            </>
          }
        />
      </div>
      <Card icon="explorer" title={t('daily')} subtitle={data.month}>
        <BarChart
          ariaLabel={t('daily')}
          bars={data.daily.map((p) => ({ label: p.period.slice(8), value: p.amount, title: money(p.amount), detail: p.period }))}
        />
      </Card>
      <div className="grid three">
        <Ranking icon="layers" title={t('topServices')} items={data.top_services} total={data.month_to_date} money={money} label={label} />
        <Ranking icon="building" title={t('topAccounts')} items={data.top_accounts} total={data.month_to_date} money={money} label={label} />
        <Ranking icon="chargeback" title={t('byChargeCategory')} items={data.by_charge_category} total={data.month_to_date} money={money} label={label} />
      </div>
      {(data.provider === '' || data.by_service_category.length > 0) && (
        <div className="grid two">
          {data.provider === '' && (
            <Ranking icon="cloud" title={t('byProvider')} items={data.by_provider} total={data.month_to_date} money={money} label={providerLabel} />
          )}
          <Ranking icon="layers" title={t('byServiceCategory')} items={data.by_service_category} total={data.month_to_date} money={money} label={categoryLabel} />
        </div>
      )}
      {data.currencies.length > 1 && <ConversionCard key={`${data.month}|${data.provider}|${data.metric}`} data={data} locale={locale} t={t} />}
      <Card icon="shieldCheck" title={t('reconciliation')} className="flush">
        {data.reconciliation.length === 0 ? (
          <EmptyState icon="shieldCheck" title={t('noReconciliation')} />
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{t('period')}</th>
                  <th className="num">{t('reference')}</th>
                  <th className="num">{t('mart')}</th>
                  <th className="num">{t('difference')}</th>
                  <th>{t('assurance')}</th>
                  <th>{t('status')}</th>
                </tr>
              </thead>
              <tbody>
                {data.reconciliation.map((r) => (
                  <tr key={`${r.source_id}-${r.reference}-${r.billing_period}-${r.currency}`}>
                    <td>
                      <span className="cell-main">{r.billing_period}</span>
                      <span className="cell-sub">{r.source_id}</span>
                    </td>
                    <td className="num">{formatMoney(r.reference_amount, r.currency, locale)}</td>
                    <td className="num">{formatMoney(r.mart_amount, r.currency, locale)}</td>
                    <td className="num">{r.difference_ratio ? `${percentOf(r.difference_ratio, 3)}%` : '—'}</td>
                    <td title={r.assurance === 'same_origin' ? t('sameOriginHint') : r.reference}>{t(`as_${r.assurance ?? 'provider_api'}`)}</td>
                    <td>
                      {!r.within_tolerance ? (
                        <Badge tone="danger" dot>
                          {t('outsideTolerance')}
                        </Badge>
                      ) : r.reconciled === false ? (
                        <StatusBadge t={t} status="cross_checked" />
                      ) : (
                        <Badge tone="success" dot>
                          {t('withinTolerance')}
                        </Badge>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
    </>
  )
}

function Ranking({
  icon,
  title,
  items,
  total,
  money,
  label,
}: {
  icon: 'layers' | 'building' | 'chargeback' | 'cloud'
  title: string
  items: Overview['top_services']
  total: string
  money: (v: string) => string
  label: (key: string) => string
}) {
  return (
    <Card icon={icon} title={title}>
      <ol className="rank">
        {items.map((i) => (
          <li key={i.key}>
            <span className="rank-name" title={i.label ? `${i.key} ${i.label}` : i.key}>
              {label(i.key)}
              {i.label ? <span className="muted"> {i.label}</span> : null}
            </span>
            <span className="rank-amount">{money(i.amount)}</span>
            <ShareBar percent={sharePercent(i.amount, total)} />
          </li>
        ))}
      </ol>
    </Card>
  )
}

// ConversionCard converts the month's totals with a rate set the tenant
// supplied. It appears only when the month has several currencies and the
// tenant has rate sets; the original amounts stay visible.
function ConversionCard({ data, locale, t }: { data: Overview; locale: Locale; t: T }) {
  const [sets, setSets] = useState<RateSet[]>([])
  const [setID, setSetID] = useState('')
  const [to, setTo] = useState(data.currency)
  const [result, setResult] = useState<{ key: string; conv?: Conversion; error?: string } | null>(null)

  useEffect(() => {
    const controller = new AbortController()
    listRateSets(controller.signal)
      .then((l) => setSets(l.rate_sets))
      .catch(() => undefined)
    return () => controller.abort()
  }, [])

  const chosen = setID || sets[0]?.rate_set_id || ''
  const key = `${data.month}|${data.metric}|${data.provider}|${to}|${chosen}`
  useEffect(() => {
    if (!chosen) return
    const controller = new AbortController()
    const k = `${data.month}|${data.metric}|${data.provider}|${to}|${chosen}`
    getConverted(data.month, data.metric, to, chosen, data.provider, controller.signal)
      .then((conv) => setResult({ key: k, conv }))
      .catch((err: unknown) => controller.signal.aborted || setResult({ key: k, error: err instanceof Error ? err.message : String(err) }))
    return () => controller.abort()
  }, [data.month, data.metric, data.provider, to, chosen])

  if (sets.length === 0) return null
  const state = result?.key === key ? result : null
  const conv = state?.conv
  return (
    <Card icon="chargeback" title={t('convTitle')} subtitle={t('convHint')}>
      <div className="filter-bar">
        <Field label={t('convRateSet')}>
          <select value={chosen} onChange={(e) => setSetID(e.target.value)}>
            {sets.map((s) => (
              <option key={s.rate_set_id} value={s.rate_set_id}>
                {s.name} · {s.effective_date} · v{s.version}
              </option>
            ))}
          </select>
        </Field>
        <Field label={t('convTo')}>
          <select value={to} onChange={(e) => setTo(e.target.value)}>
            {data.currencies.map((c) => (
              <option key={c} value={c}>
                {c}
              </option>
            ))}
          </select>
        </Field>
      </div>
      {state === null && <Loading label={t('loading')} />}
      {state?.error && (
        <Notice tone="danger" role="alert">
          {state.error}
        </Notice>
      )}
      {conv && (
        <div className="table-wrap" data-testid="conversion">
          <table className="compact">
            <thead>
              <tr>
                <th>{t('currency')}</th>
                <th className="num">{t('convOriginal')}</th>
                <th className="num">{t('convRate')}</th>
                <th className="num">{t('convConverted')}</th>
              </tr>
            </thead>
            <tbody>
              {conv.lines.map((l) => (
                <tr key={l.currency}>
                  <td>{l.currency}</td>
                  <td className="num">{formatMoney(l.amount, l.currency, locale)}</td>
                  <td className="num mono">{l.rate ?? '—'}</td>
                  <td className="num">{l.converted ? formatMoney(l.converted, conv.to_currency, locale) : '—'}</td>
                </tr>
              ))}
              <tr>
                <td>
                  <strong>{t('convTotal')}</strong>
                </td>
                <td />
                <td />
                <td className="num">
                  <strong>{formatMoney(conv.total, conv.to_currency, locale)}</strong>{' '}
                  {!conv.complete && (
                    <Badge tone="warning" dot>
                      {t('convIncomplete')}
                    </Badge>
                  )}
                </td>
              </tr>
            </tbody>
          </table>
          {conv.missing.length > 0 && (
            <Notice tone="warning">
              {t('convMissing')}: {conv.missing.join(', ')}
            </Notice>
          )}
        </div>
      )}
    </Card>
  )
}