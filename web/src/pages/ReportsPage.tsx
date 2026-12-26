import { useCallback, useEffect, useState } from 'react'

import { getReport, getReportSchedule, listReports, reportFileURL, requestReport, setReportSchedule, type Report, type ReportSchedule } from '../api/client'
import { addMonths, monthOf } from '../format'
import type { Locale, MessageKey } from '../i18n'

type Props = { locale: Locale; t: (key: MessageKey) => string; permissions: string[] }

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

// ReportsPage generates monthly and chargeback reports (Excel, PDF,
// evidence pack) and holds the monthly schedule (F15).
export function ReportsPage({ locale, t, permissions }: Props) {
  const [reports, setReports] = useState<Report[]>([])
  const [open, setOpen] = useState<Report | null>(null)
  const [month, setMonth] = useState(() => addMonths(monthOf(new Date()), -1))
  const [kind, setKind] = useState<'monthly' | 'chargeback'>('monthly')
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
    if (!reports.some((x) => x.status === 'pending')) return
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

  return (
    <section aria-labelledby="reports-title">
      <h2 id="reports-title">{t('navReports')}</h2>
      <p className="muted">{t('rpEvidenceNote')}</p>
      {notice && <p role="alert">{notice}</p>}
      {permissions.includes('reports:create') && (
        <form
          className="toolbar"
          onSubmit={(e) => {
            e.preventDefault()
            setNotice('')
            requestReport({ kind, billing_period: month, locale, ...(kind === 'chargeback' ? { version: Number(version) } : {}) })
              .then(() => reload())
              .catch((err: unknown) => setNotice(message(err)))
          }}
        >
          <label>
            {t('month')} <input type="month" value={month} onChange={(e) => setMonth(e.target.value)} />
          </label>
          <select aria-label={t('rpKind')} value={kind} onChange={(e) => setKind(e.target.value === 'chargeback' ? 'chargeback' : 'monthly')}>
            <option value="monthly">{t('rpMonthly')}</option>
            <option value="chargeback">{t('rpChargeback')}</option>
          </select>
          {kind === 'chargeback' && (
            <input aria-label={t('cbVersion')} type="number" min={1} size={3} value={version} onChange={(e) => setVersion(e.target.value)} />
          )}
          <button type="submit">{t('rpGenerate')}</button>
        </form>
      )}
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
              <td>{r.billing_period}</td>
              <td>
                {r.kind === 'chargeback' ? `${t('rpChargeback')} v${r.version ?? ''}` : t('rpMonthly')}
                {!r.requested_by && ` (${t('rpScheduled')})`}
              </td>
              <td>{r.status === 'failed' ? `${r.status}: ${r.error ?? ''}` : r.status}</td>
              <td>{new Date(r.created_at).toLocaleString(locale)}</td>
              <td>
                {r.status === 'ready' && (
                  <button
                    type="button"
                    onClick={() =>
                      getReport(r.report_id)
                        .then(setOpen)
                        .catch((err: unknown) => setNotice(message(err)))
                    }
                  >
                    {t('rpFiles')}
                  </button>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {open && (
        <div aria-label={t('rpFiles')}>
          <h3>
            {open.billing_period} · {open.kind}
          </h3>
          <ul>
            {(open.files ?? []).map((f) => (
              <li key={f.name}>
                <a href={reportFileURL(open.report_id, f.name)}>{f.name}</a> ({Math.ceil(f.size_bytes / 1024)} KiB) <code title="SHA-256">{f.sha256}</code>
              </li>
            ))}
          </ul>
        </div>
      )}
      {schedule && (
        <form
          className="toolbar"
          aria-label={t('rpSchedule')}
          onSubmit={(e) => {
            e.preventDefault()
            setReportSchedule(schedule)
              .then(setSchedule)
              .catch((err: unknown) => setNotice(message(err)))
          }}
        >
          <strong>{t('rpSchedule')}</strong>
          <label>
            <input type="checkbox" checked={schedule.enabled} onChange={(e) => setSchedule({ ...schedule, enabled: e.target.checked })} />{' '}
            {t('rpScheduleEnabled')}
          </label>
          <label>
            {t('rpScheduleDay')}{' '}
            <input type="number" min={1} max={28} value={schedule.day} onChange={(e) => setSchedule({ ...schedule, day: Number(e.target.value) })} />
          </label>
          <select aria-label={t('switchLanguage')} value={schedule.locale} onChange={(e) => setSchedule({ ...schedule, locale: e.target.value === 'en' ? 'en' : 'vi' })}>
            <option value="vi">Tiếng Việt</option>
            <option value="en">English</option>
          </select>
          <button type="submit">{t('save')}</button>
        </form>
      )}
    </section>
  )
}
