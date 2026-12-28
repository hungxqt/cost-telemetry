import { useCallback, useEffect, useState } from 'react'

import { getReport, getReportSchedule, listReports, reportFileURL, requestReport, setReportSchedule, type Report, type ReportSchedule } from '../api/client'
import { Icon } from '../components/Icon'
import { Card, EmptyState, Field, MonthStepper, Notice, PageHeader, Segmented, StatusBadge, Switch, type T } from '../components/ui'
import { addMonths, monthOf, shortDateTime } from '../format'
import type { Locale } from '../i18n'

type Props = { locale: Locale; t: T; permissions: string[] }
type Kind = 'monthly' | 'chargeback'

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

// ReportsPage generates monthly and chargeback reports (Excel, PDF,
// evidence pack) and holds the monthly schedule (F15).
export function ReportsPage({ locale, t, permissions }: Props) {
  const [reports, setReports] = useState<Report[] | null>(null)
  const [open, setOpen] = useState<Report | null>(null)
  const [month, setMonth] = useState(() => addMonths(monthOf(new Date()), -1))
  const [kind, setKind] = useState<Kind>('monthly')
  const [version, setVersion] = useState('1')
  const [schedule, setSchedule] = useState<ReportSchedule | null>(null)
  const [notice, setNotice] = useState('')
  const reload = useCallback((signal?: AbortSignal) => {
    listReports(signal)
      .then((r) => setReports(r.reports))
      .catch((err: unknown) => signal?.aborted || setNotice(message(err)))
  }, [])
  // Reads the list again while a report is being generated.
  useEffect(() => {
    if (!reports?.some((x) => x.status === 'pending')) return
    const id = window.setTimeout(() => reload(), 3000)
    return () => window.clearTimeout(id)
  }, [reports, reload])
  useEffect(() => {
    const controller = new AbortController()
    reload(controller.signal)
    if (permissions.includes('reports:schedule')) {
      getReportSchedule(controller.signal)
        .then(setSchedule)
        .catch(() => undefined)
    }
    return () => controller.abort()
  }, [reload, permissions])

  const canCreate = permissions.includes('reports:create')
  const kindLabel = (r: Report) => (r.kind === 'chargeback' ? `${t('rpChargeback')} v${r.version ?? ''}` : t('rpMonthly'))

  return (
    <section aria-labelledby="reports-title" className="page">
      <PageHeader id="reports-title" title={t('navReports')} subtitle={t('rpEvidenceNote')} />
      {notice && (
        <Notice tone="danger" role="alert">
          {notice}
        </Notice>
      )}
      <div className={canCreate || schedule ? 'grid side' : 'grid'}>
        {(canCreate || schedule) && (
          <div className="stack">
            {canCreate && (
              <Card icon="plus" title={t('rpNewTitle')}>
                <form
                  className="stack"
                  onSubmit={(e) => {
                    e.preventDefault()
                    setNotice('')
                    requestReport({ kind, billing_period: month, locale, ...(kind === 'chargeback' ? { version: Number(version) } : {}) })
                      .then(() => reload())
                      .catch((err: unknown) => setNotice(message(err)))
                  }}
                >
                  <MonthStepper t={t} label={t('month')} value={month} onChange={setMonth} />
                  <div className="field">
                    <span className="field-label">{t('rpKind')}</span>
                    <Segmented<Kind>
                      label={t('rpKind')}
                      value={kind}
                      onChange={setKind}
                      options={[
                        { value: 'monthly', label: t('rpMonthly') },
                        { value: 'chargeback', label: t('rpChargeback') },
                      ]}
                    />
                  </div>
                  {kind === 'chargeback' && (
                    <Field label={t('cbVersion')}>
                      <input type="number" min={1} value={version} onChange={(e) => setVersion(e.target.value)} />
                    </Field>
                  )}
                  <div className="form-actions">
                    <button type="submit" className="primary">
                      <Icon name="reports" />
                      {t('rpGenerate')}
                    </button>
                  </div>
                </form>
              </Card>
            )}
            {schedule && (
              <Card icon="calendar" title={t('rpSchedule')}>
                <form
                  className="stack"
                  aria-label={t('rpSchedule')}
                  onSubmit={(e) => {
                    e.preventDefault()
                    setReportSchedule(schedule)
                      .then(setSchedule)
                      .catch((err: unknown) => setNotice(message(err)))
                  }}
                >
                  <Switch label={t('rpScheduleEnabled')} checked={schedule.enabled} onChange={(enabled) => setSchedule({ ...schedule, enabled })} />
                  <div className="form-grid">
                    <Field label={t('rpScheduleDay')}>
                      <input type="number" min={1} max={28} value={schedule.day} onChange={(e) => setSchedule({ ...schedule, day: Number(e.target.value) })} />
                    </Field>
                    <Field label={t('language')}>
                      <select value={schedule.locale} onChange={(e) => setSchedule({ ...schedule, locale: e.target.value === 'en' ? 'en' : 'vi' })}>
                        <option value="vi">Tiếng Việt</option>
                        <option value="en">English</option>
                      </select>
                    </Field>
                  </div>
                  <div className="form-actions">
                    <button type="submit">{t('save')}</button>
                  </div>
                </form>
              </Card>
            )}
          </div>
        )}
        <div className="stack">
          <Card icon="reports" title={t('rpList')} className="flush">
            {reports?.length === 0 && <EmptyState icon="reports" title={t('rpNone')} />}
            {reports && reports.length > 0 && (
              <div className="table-wrap">
                <table>
                  <thead>
                    <tr>
                      <th>{t('month')}</th>
                      <th>{t('rpKind')}</th>
                      <th>{t('rpStatus')}</th>
                      <th>{t('rpCreated')}</th>
                      <th />
                    </tr>
                  </thead>
                  <tbody>
                    {reports.map((r) => (
                      <tr key={r.report_id}>
                        <td className="cell-main">{r.billing_period}</td>
                        <td>
                          {kindLabel(r)}
                          <span className="cell-sub">
                            {r.locale.toUpperCase()}
                            {!r.requested_by && ` · ${t('rpScheduled')}`}
                          </span>
                        </td>
                        <td>
                          <StatusBadge t={t} status={r.status} />
                          {r.status === 'failed' && r.error && <span className="cell-sub">{r.error}</span>}
                        </td>
                        <td>{shortDateTime(r.created_at, locale)}</td>
                        <td className="actions">
                          {r.status === 'ready' && (
                            <button
                              type="button"
                              className="sm"
                              onClick={() =>
                                getReport(r.report_id)
                                  .then(setOpen)
                                  .catch((err: unknown) => setNotice(message(err)))
                              }
                            >
                              <Icon name="file" size={14} />
                              {t('rpFiles')}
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
          {open && (
            <Card icon="file" title={`${t('rpFiles')} · ${open.billing_period}`} subtitle={kindLabel(open)}>
              <ul className="item-list" aria-label={t('rpFiles')}>
                {(open.files ?? []).map((f) => (
                  <li key={f.name}>
                    <div>
                      <span className="cell-main">{f.name}</span>
                      <span className="cell-sub">
                        {Math.ceil(f.size_bytes / 1024)} KiB · SHA-256 <code title={f.sha256}>{f.sha256.slice(0, 16)}…</code>
                      </span>
                    </div>
                    <a className="btn sm primary" href={reportFileURL(open.report_id, f.name)} aria-label={`${t('download')} ${f.name}`}>
                      <Icon name="download" size={14} />
                      {t('download')}
                    </a>
                  </li>
                ))}
              </ul>
            </Card>
          )}
        </div>
      </div>
    </section>
  )
}
