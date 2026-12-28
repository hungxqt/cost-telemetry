import { useEffect, useState } from 'react'

import { getCatalog, listDimensionValues, queryCost, type CostCatalog, type CostQuery, type CostQueryResult, type Metric } from '../api/client'
import { BarChart } from '../components/BarChart'
import { Icon } from '../components/Icon'
import { Card, EmptyState, Field, Loading, Notice, PageHeader, ShareBar, type T } from '../components/ui'
import { addMonths, formatMoney, monthOf, sharePercent, sumDecimals } from '../format'
import type { Locale } from '../i18n'

type Props = { locale: Locale; t: T }
type Granularity = 'day' | 'month' | 'total'

type State = { kind: 'idle' } | { kind: 'loading' } | { kind: 'ready'; data: CostQueryResult } | { kind: 'error'; message: string }

const metrics: Metric[] = ['billed_cost', 'effective_cost', 'list_cost']
const granularities: Granularity[] = ['day', 'month', 'total']

export function ExplorerPage({ locale, t }: Props) {
  const thisMonth = monthOf(new Date())
  const [metric, setMetric] = useState<Metric>('billed_cost')
  const [start, setStart] = useState(`${addMonths(thisMonth, -5)}-01`)
  const [end, setEnd] = useState(`${addMonths(thisMonth, 1)}-01`)
  const [granularity, setGranularity] = useState<Granularity>('month')
  const [groupBy, setGroupBy] = useState('service')
  const [tagKey, setTagKey] = useState('')
  const [filterDim, setFilterDim] = useState('')
  const [filterValues, setFilterValues] = useState<string[]>([])
  const [options, setOptions] = useState<string[]>([])
  const [catalog, setCatalog] = useState<CostCatalog | null>(null)
  const [state, setState] = useState<State>({ kind: 'idle' })

  useEffect(() => {
    const controller = new AbortController()
    getCatalog(controller.signal)
      .then(setCatalog)
      .catch(() => undefined)
    return () => controller.abort()
  }, [])

  useEffect(() => {
    if (!filterDim) {
      return
    }
    const controller = new AbortController()
    listDimensionValues(filterDim, start, end, controller.signal)
      .then((r) => setOptions(r.values.map((v) => v.value)))
      .catch(() => setOptions([]))
    return () => controller.abort()
  }, [filterDim, start, end])

  const dimension = groupBy === 'tag' ? (tagKey ? `tag:${tagKey}` : '') : groupBy

  const run = () => {
    const query: CostQuery = { metric, start, end, granularity, group_by: dimension ? [dimension] : [] }
    if (filterDim && filterValues.length > 0) {
      query.filters = [{ dimension: filterDim, values: filterValues }]
    }
    setState({ kind: 'loading' })
    queryCost(query)
      .then((data) => setState({ kind: 'ready', data }))
      .catch((err: unknown) => setState({ kind: 'error', message: err instanceof Error ? err.message : String(err) }))
  }

  const dims = catalog?.dimensions.map((d) => d.name) ?? ['service', 'account', 'region', 'charge_category', 'usage_type']

  return (
    <section aria-labelledby="explorer-title" className="page">
      <PageHeader id="explorer-title" title={t('navExplorer')} subtitle={t('subExplorer')} />
      <Card icon="filter" title={t('exQuery')}>
        <form
          onSubmit={(e) => {
            e.preventDefault()
            run()
          }}
        >
          <div className="form-grid">
            <Field label={t('metric')}>
              <select value={metric} onChange={(e) => setMetric(e.target.value as Metric)}>
                {metrics.map((m) => (
                  <option key={m} value={m}>
                    {t(`metric_${m}`)}
                  </option>
                ))}
              </select>
            </Field>
            <Field label={t('start')}>
              <input type="date" value={start} onChange={(e) => setStart(e.target.value)} required />
            </Field>
            <Field label={t('end')}>
              <input type="date" value={end} onChange={(e) => setEnd(e.target.value)} required />
            </Field>
            <Field label={t('granularity')}>
              <select value={granularity} onChange={(e) => setGranularity(e.target.value as Granularity)}>
                {granularities.map((g) => (
                  <option key={g} value={g}>
                    {t(`granularity_${g}`)}
                  </option>
                ))}
              </select>
            </Field>
            <Field label={t('groupBy')}>
              <select value={groupBy} onChange={(e) => setGroupBy(e.target.value)}>
                <option value="">{t('none')}</option>
                {dims.map((d) => (
                  <option key={d} value={d}>
                    {d}
                  </option>
                ))}
                <option value="tag">tag:…</option>
              </select>
            </Field>
            {groupBy === 'tag' && (
              <Field label={t('tagKey')}>
                <input placeholder="user_project" value={tagKey} onChange={(e) => setTagKey(e.target.value.trim())} />
              </Field>
            )}
            <Field label={t('filter')}>
              <select
                value={filterDim}
                onChange={(e) => {
                  setFilterDim(e.target.value)
                  setFilterValues([])
                }}
              >
                <option value="">{t('none')}</option>
                {dims.map((d) => (
                  <option key={d} value={d}>
                    {d}
                  </option>
                ))}
              </select>
            </Field>
            {filterDim && (
              <Field label={t('filterValues')}>
                <select multiple size={4} value={filterValues} onChange={(e) => setFilterValues(Array.from(e.target.selectedOptions, (o) => o.value))}>
                  {options.map((o) => (
                    <option key={o} value={o}>
                      {o || '—'}
                    </option>
                  ))}
                </select>
              </Field>
            )}
            <div className="form-actions">
              <button type="submit" className="primary">
                <Icon name="play" />
                {t('run')}
              </button>
            </div>
          </div>
        </form>
      </Card>
      {state.kind === 'idle' && (
        <Card>
          <EmptyState icon="explorer" title={t('exResult')}>
            {t('exHint')}
          </EmptyState>
        </Card>
      )}
      {state.kind === 'loading' && <Loading label={t('loading')} />}
      {state.kind === 'error' && (
        <Notice tone="danger" role="alert">
          {t('error')}: {state.message}
        </Notice>
      )}
      {state.kind === 'ready' && <ResultView data={state.data} locale={locale} t={t} />}
    </section>
  )
}

function ResultView({ data, locale, t }: { data: CostQueryResult; locale: Locale; t: T }) {
  const currency = Object.keys(data.totals)[0] ?? 'USD'
  const series = data.series.filter((s) => s.currency === currency)
  const periods = Array.from(new Set(series.flatMap((s) => s.points.map((p) => p.period)))).sort()
  if (series.length === 0) {
    return (
      <Card>
        <EmptyState icon="explorer" title={t('noResult')} />
      </Card>
    )
  }
  const money = (v: string) => formatMoney(v, currency, locale)
  const total = data.totals[currency] ?? '0'
  const totalsByPeriod = periods.map((period) => {
    const parts = series.flatMap((s) => s.points.filter((p) => p.period === period).map((p) => p.amount))
    return { period, amount: sumDecimals(parts) }
  })
  const name = (key: string[], other: boolean) => (other ? t('other') : key.length === 0 ? t('total') : key.map((k) => k || '—').join(' / '))
  const periodLabel = (p: string) => (data.granularity === 'day' ? p : p.slice(0, 7))
  return (
    <Card
      icon="explorer"
      title={t('exResult')}
      subtitle={`${data.start} → ${data.end}`}
      actions={
        <span className="stat-value small">
          {t('total')}: <strong data-testid="query-total">{money(total)}</strong>
        </span>
      }
    >
      {periods.length > 1 && (
        <BarChart
          ariaLabel={t('total')}
          bars={totalsByPeriod.map((p) => ({
            label: data.granularity === 'day' ? p.period.slice(5) : p.period.slice(0, 7),
            value: p.amount,
            title: money(p.amount),
            detail: periodLabel(p.period),
          }))}
        />
      )}
      <div className="table-wrap">
        <table className="matrix">
          <thead>
            <tr>
              <th>{t('group')}</th>
              {periods.length <= 13 &&
                periods.map((p) => (
                  <th key={p} className="num">
                    {periodLabel(p)}
                  </th>
                ))}
              <th className="num">{t('total')}</th>
              <th>{t('cbShare')}</th>
            </tr>
          </thead>
          <tbody>
            {series.map((s) => (
              <tr key={`${s.other}-${s.key.join('|')}`}>
                <td className="cell-main">{name(s.key, s.other)}</td>
                {periods.length <= 13 &&
                  periods.map((p) => {
                    const point = s.points.find((x) => x.period === p)
                    return (
                      <td key={p} className="num">
                        {point ? money(point.amount) : ''}
                      </td>
                    )
                  })}
                <td className="num cell-main">{money(s.total)}</td>
                <td>
                  <div className="progress-cell">
                    <ShareBar percent={sharePercent(s.total, total)} />
                  </div>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </Card>
  )
}
