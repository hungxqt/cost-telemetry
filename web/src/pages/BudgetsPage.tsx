import { useEffect, useState } from 'react'

import {
  ApiError,
  budgetTemplateURL,
  getBudgetStatus,
  importBudget,
  listBudgetVersions,
  submitBudget,
  type BudgetStatus,
  type BudgetVersion,
  type RowError,
} from '../api/client'
import { Icon } from '../components/Icon'
import { Card, EmptyState, Field, MonthStepper, Notice, PageHeader, ShareBar, StatusBadge, type T, type Tone } from '../components/ui'
import { formatMoney, monthOf, roundDecimal, shortDateTime } from '../format'
import type { Locale } from '../i18n'

type Props = {
  locale: Locale
  t: T
  permissions: readonly string[]
  userID: string | undefined
}

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

function usageTone(percent: string | undefined): Tone {
  if (percent === undefined) return 'neutral'
  const p = Number(roundDecimal(percent, 0))
  return p >= 100 ? 'danger' : p >= 80 ? 'warning' : 'success'
}

export function BudgetsPage({ locale, t, permissions, userID }: Props) {
  const canImport = permissions.includes('budgets:import')
  const [month, setMonth] = useState(() => monthOf(new Date()))
  const [status, setStatus] = useState<BudgetStatus | null>(null)
  const [versions, setVersions] = useState<BudgetVersion[] | null>(null)
  const [notice, setNotice] = useState('')
  const [rowErrors, setRowErrors] = useState<RowError[]>([])
  const [refresh, setRefresh] = useState(0)
  const [name, setName] = useState('')
  const [currency, setCurrency] = useState('USD')
  const [metric, setMetric] = useState('billed_cost')
  const [file, setFile] = useState<File | null>(null)

  useEffect(() => {
    const controller = new AbortController()
    getBudgetStatus(month, controller.signal)
      .then(setStatus)
      .catch((err: unknown) => controller.signal.aborted || setNotice(message(err)))
    listBudgetVersions(controller.signal)
      .then((r) => setVersions(r.versions))
      .catch((err: unknown) => controller.signal.aborted || setNotice(message(err)))
    return () => controller.abort()
  }, [month, refresh])

  const upload = () => {
    if (!file) return
    setRowErrors([])
    importBudget(file, name, currency, metric)
      .then((v) => {
        setNotice(`${t('version')} ${v.version_no}: ${t('done')}`)
        setName('')
        setFile(null)
        setRefresh((n) => n + 1)
      })
      .catch((err: unknown) => {
        setNotice(err instanceof ApiError && err.code === 'invalid_file' ? t('importErrors') : message(err))
        if (err instanceof ApiError) setRowErrors(err.rowErrors)
      })
  }

  const submit = (id: string) =>
    submitBudget(id)
      .then(() => {
        setNotice(t('submitted'))
        setRefresh((n) => n + 1)
      })
      .catch((err: unknown) => setNotice(message(err)))

  const budgetCurrency = status?.version?.currency ?? 'USD'

  return (
    <section aria-labelledby="budgets-title" className="page">
      <PageHeader
        id="budgets-title"
        title={t('navBudgets')}
        subtitle={t('subBudgets')}
        actions={
          canImport && (
            <a className="btn" href={budgetTemplateURL} download>
              <Icon name="download" />
              {t('budgetTemplate')}
            </a>
          )
        }
      />
      {notice && <Notice role="status">{notice}</Notice>}

      <Card
        icon="budgets"
        title={t('budgetStatus')}
        className="flush"
        subtitle={
          status?.version
            ? `${t('version')} ${status.version.version_no} · ${status.version.name}${status.data_through_date ? ` · ${t('dataThrough')} ${status.data_through_date}` : ''}`
            : undefined
        }
        actions={<MonthStepper t={t} label={t('month')} value={month} onChange={setMonth} />}
      >
        {status && !status.version && <EmptyState icon="budgets" title={t('noActiveBudget')} />}
        {status?.version && (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{t('scope')}</th>
                  <th className="num">{t('budget')}</th>
                  <th className="num">{t('actual')}</th>
                  <th>{t('percentUsed')}</th>
                  <th className="num">{t('forecast')}</th>
                </tr>
              </thead>
              <tbody>
                {status.lines.map((l) => {
                  const tone = usageTone(l.percent)
                  return (
                    <tr key={l.line_no} className={tone === 'danger' ? 'alert' : undefined}>
                      <td className="cell-main">{l.dimension === '' ? t('wholeTenant') : `${l.dimension} = ${l.value}`}</td>
                      <td className="num">{formatMoney(l.amount, budgetCurrency, locale)}</td>
                      <td className="num">
                        {formatMoney(l.actual, budgetCurrency, locale)}
                        {l.other_currencies && Object.keys(l.other_currencies).length > 0 && (
                          <span className="cell-sub">
                            {t('otherCurrencies')}: {Object.entries(l.other_currencies)
                              .map(([cur, amt]) => formatMoney(amt, cur, locale))
                              .join(' · ')}
                          </span>
                        )}
                      </td>
                      <td>
                        <div className="progress-cell">
                          <span className="num">{l.percent === undefined ? '—' : `${roundDecimal(l.percent, 1)}%`}</span>
                          <ShareBar percent={l.percent === undefined ? 0 : Number(roundDecimal(l.percent, 1))} tone={tone} />
                        </div>
                      </td>
                      <td className="num">{l.forecast === undefined ? '—' : formatMoney(l.forecast, budgetCurrency, locale)}</td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      <div className={canImport ? 'grid side' : 'grid'}>
        {canImport && (
          <Card icon="plus" title={t('budgetImport')}>
            <form
              className="stack"
              onSubmit={(e) => {
                e.preventDefault()
                upload()
              }}
            >
              <Field label={t('budgetName')}>
                <input required value={name} onChange={(e) => setName(e.target.value)} />
              </Field>
              <div className="form-grid">
                <Field label={t('currency')}>
                  <input value={currency} maxLength={3} onChange={(e) => setCurrency(e.target.value.toUpperCase())} />
                </Field>
                <Field label={t('metric')}>
                  <select value={metric} onChange={(e) => setMetric(e.target.value)}>
                    <option value="billed_cost">{t('metric_billed_cost')}</option>
                    <option value="effective_cost">{t('metric_effective_cost')}</option>
                  </select>
                </Field>
              </div>
              <Field label={t('importFile')}>
                <input
                  type="file"
                  required
                  accept=".xlsx,application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
                  onChange={(e) => setFile(e.target.files?.[0] ?? null)}
                />
              </Field>
              <div className="form-actions">
                <button type="submit" className="primary">
                  <Icon name="plus" />
                  {t('budgetImport')}
                </button>
              </div>
            </form>
            {rowErrors.length > 0 && (
              <div className="table-wrap">
                <table aria-label={t('importErrors')}>
                  <thead>
                    <tr>
                      <th className="num">{t('row')}</th>
                      <th>{t('column')}</th>
                      <th>{t('error')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {rowErrors.map((e, i) => (
                      <tr key={i}>
                        <td className="num">{e.row || '—'}</td>
                        <td>{e.column ?? ''}</td>
                        <td>{e.message}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </Card>
        )}

        <Card icon="layers" title={t('versions')} className="flush">
          {versions?.length === 0 && <EmptyState icon="layers" title={t('noVersions')} />}
          {versions && versions.length > 0 && (
            <div className="table-wrap">
              <table>
                <thead>
                  <tr>
                    <th className="num">#</th>
                    <th>{t('budgetName')}</th>
                    <th>{t('status')}</th>
                    <th className="num">{t('lines')}</th>
                    <th className="num">{t('total')}</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {versions.map((v) => (
                    <tr key={v.version_id}>
                      <td className="num">v{v.version_no}</td>
                      <td>
                        <span className="cell-main">{v.name}</span>
                        <span className="cell-sub">
                          {v.source_filename} · {shortDateTime(v.created_at, locale)}
                        </span>
                      </td>
                      <td>
                        <StatusBadge t={t} status={v.status} />
                      </td>
                      <td className="num">{v.line_count}</td>
                      <td className="num">{formatMoney(v.total_amount, v.currency, locale)}</td>
                      <td className="actions">
                        {canImport && v.status === 'draft' && v.created_by === userID && (
                          <button type="button" className="sm primary" onClick={() => void submit(v.version_id)}>
                            {t('submitForApproval')}
                          </button>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>
      </div>
    </section>
  )
}
