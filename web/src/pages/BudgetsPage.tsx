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
import { formatMoney, monthOf, roundDecimal } from '../format'
import type { Locale, MessageKey } from '../i18n'

type Props = {
  locale: Locale
  t: (key: MessageKey) => string
  permissions: readonly string[]
  userID: string | undefined
}

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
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

  return (
    <section aria-labelledby="budgets-title">
      <h2 id="budgets-title">{t('navBudgets')}</h2>
      {notice && <p role="status">{notice}</p>}

      <h3>{t('budgetStatus')}</h3>
      <div className="toolbar">
        <label>
          {t('month')} <input type="month" value={month} onChange={(e) => e.target.value && setMonth(e.target.value)} />
        </label>
        {status?.version && (
          <span className="muted">
            {t('version')} {status.version.version_no} · {status.version.name}
            {status.data_through_date && ` · ${t('dataThrough')} ${status.data_through_date}`}
          </span>
        )}
      </div>
      {status && !status.version && <p>{t('noActiveBudget')}</p>}
      {status?.version && (
        <table>
          <thead>
            <tr>
              <th>{t('scope')}</th>
              <th className="num">{t('budget')}</th>
              <th className="num">{t('actual')}</th>
              <th className="num">{t('percentUsed')}</th>
              <th className="num">{t('forecast')}</th>
            </tr>
          </thead>
          <tbody>
            {status.lines.map((l) => {
              const over = l.percent !== undefined && Number(roundDecimal(l.percent, 0)) >= 100
              return (
                <tr key={l.line_no} className={over ? 'alert' : undefined}>
                  <td>{l.dimension === '' ? t('wholeTenant') : `${l.dimension} = ${l.value}`}</td>
                  <td className="num">{formatMoney(l.amount, status.version?.currency ?? 'USD', locale)}</td>
                  <td className="num">{formatMoney(l.actual, status.version?.currency ?? 'USD', locale)}</td>
                  <td className="num">{l.percent === undefined ? '—' : `${roundDecimal(l.percent, 1)}%`}</td>
                  <td className="num">{l.forecast === undefined ? '—' : formatMoney(l.forecast, status.version?.currency ?? 'USD', locale)}</td>
                </tr>
              )
            })}
          </tbody>
        </table>
      )}

      {canImport && (
        <>
          <h3>{t('budgetImport')}</h3>
          <form
            className="toolbar"
            onSubmit={(e) => {
              e.preventDefault()
              upload()
            }}
          >
            <a className="button" href={budgetTemplateURL} download>
              {t('budgetTemplate')}
            </a>
            <input required aria-label={t('budgetName')} placeholder={t('budgetName')} value={name} onChange={(e) => setName(e.target.value)} />
            <input
              aria-label={t('currency')}
              value={currency}
              maxLength={3}
              size={4}
              onChange={(e) => setCurrency(e.target.value.toUpperCase())}
            />
            <select aria-label={t('metric')} value={metric} onChange={(e) => setMetric(e.target.value)}>
              <option value="billed_cost">{t('metric_billed_cost')}</option>
              <option value="effective_cost">{t('metric_effective_cost')}</option>
            </select>
            <input
              type="file"
              required
              aria-label={t('importFile')}
              accept=".xlsx,application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
              onChange={(e) => setFile(e.target.files?.[0] ?? null)}
            />
            <button type="submit">{t('budgetImport')}</button>
          </form>
          {rowErrors.length > 0 && (
            <table aria-label={t('importErrors')}>
              <thead>
                <tr>
                  <th>{t('row')}</th>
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
          )}
        </>
      )}

      <h3>{t('versions')}</h3>
      <table>
        <thead>
          <tr>
            <th className="num">{t('version')}</th>
            <th>{t('budgetName')}</th>
            <th>{t('status')}</th>
            <th className="num">{t('lines')}</th>
            <th className="num">{t('total')}</th>
            <th />
          </tr>
        </thead>
        <tbody>
          {versions?.map((v) => (
            <tr key={v.version_id}>
              <td className="num">{v.version_no}</td>
              <td>
                {v.name} <span className="muted">{v.source_filename}</span>
              </td>
              <td>{v.status}</td>
              <td className="num">{v.line_count}</td>
              <td className="num">{formatMoney(v.total_amount, v.currency, locale)}</td>
              <td>
                {canImport && v.status === 'draft' && v.created_by === userID && (
                  <button type="button" onClick={() => void submit(v.version_id)}>
                    {t('submitForApproval')}
                  </button>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  )
}
