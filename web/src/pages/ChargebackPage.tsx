import { useCallback, useEffect, useState } from 'react'

import {
  addAdjustment,
  deleteAdjustment,
  getChargebackMapping,
  getChargebackPeriod,
  journalURL,
  listCostCenters,
  requestPeriodVersion,
  saveCostCenter,
  saveInvoice,
  setChargebackMapping,
  type ChargebackMapping,
  type ChargebackPeriod,
  type CostCenter,
} from '../api/client'
import { addMonths, formatMoney, monthOf } from '../format'
import type { Locale, MessageKey } from '../i18n'

type Props = { locale: Locale; t: (key: MessageKey) => string; permissions: string[] }

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

// ChargebackPage closes billing periods into immutable versions (F13).
export function ChargebackPage({ locale, t, permissions }: Props) {
  const canManage = permissions.includes('chargeback:manage')
  const [month, setMonth] = useState(() => addMonths(monthOf(new Date()), -1))
  const [data, setData] = useState<ChargebackPeriod | null>(null)
  const [centers, setCenters] = useState<CostCenter[]>([])
  const [mapping, setMapping] = useState<ChargebackMapping | null>(null)
  const [notice, setNotice] = useState('')
  const [reason, setReason] = useState('')
  const [override, setOverride] = useState('')

  const reload = useCallback(
    (signal?: AbortSignal) => {
      getChargebackPeriod(month, signal)
        .then(setData)
        .catch((err: unknown) => signal?.aborted || setNotice(message(err)))
      listCostCenters(signal)
        .then((r) => setCenters(r.cost_centers))
        .catch(() => undefined)
      getChargebackMapping(signal)
        .then(setMapping)
        .catch(() => undefined)
    },
    [month],
  )
  useEffect(() => {
    const controller = new AbortController()
    reload(controller.signal)
    return () => controller.abort()
  }, [reload])

  const run = (p: Promise<unknown>) => {
    setNotice('')
    p.then(() => reload()).catch((err: unknown) => setNotice(message(err)))
  }
  const center = (id: string) => (id === '' ? t('cbUnallocated') : `${id} ${centers.find((c) => c.cost_center_id === id)?.name ?? ''}`)
  const pending = data?.versions.some((v) => v.status === 'pending') ?? false

  return (
    <section aria-labelledby="chargeback-title">
      <h2 id="chargeback-title">{t('navChargeback')}</h2>
      {notice && <p role="alert">{notice}</p>}
      <div className="toolbar">
        <label>
          {t('month')} <input type="month" value={month} onChange={(e) => setMonth(e.target.value)} />
        </label>
        {data && (
          <span className="muted">
            {data.status === 'locked' ? `${t('cbLocked')} v${data.current_version ?? ''}` : t('cbOpen')} · {t('cbDimension')}: {data.dimension}
          </span>
        )}
      </div>

      {data && (
        <>
          <h3>{data.status === 'locked' ? t('cbCurrentData') : t('cbPreview')}</h3>
          <table>
            <thead>
              <tr>
                <th>{t('cbCostCenter')}</th>
                <th>{t('cbUsage')}</th>
                <th>{t('cbAdjustments')}</th>
                <th>{t('cbTotal')}</th>
              </tr>
            </thead>
            <tbody>
              {data.preview.map((c) => (
                <tr key={`${c.cost_center_id}/${c.currency}`}>
                  <td>{center(c.cost_center_id)}</td>
                  <td className="num">{formatMoney(c.usage, c.currency, locale)}</td>
                  <td className="num">{formatMoney(c.adjustments, c.currency, locale)}</td>
                  <td className="num">{formatMoney(c.total, c.currency, locale)}</td>
                </tr>
              ))}
            </tbody>
          </table>
          {data.drift.length > 0 && (
            <p role="status">
              {t('cbDrift')}:{' '}
              {data.drift.map((d) => `${formatMoney(d.difference, d.currency, locale)}`).join('; ')}
            </p>
          )}

          <h3>{t('cbReconciliation')}</h3>
          <ul>
            {data.reconciliation.map((r) => (
              <li key={`${r.source_id}/${r.currency}`}>
                {r.source_id}: {formatMoney(r.mart_billed_cost, r.currency, locale)} · {r.invoice ? `${t('cbInvoice')} ${formatMoney(r.invoice.amount, r.currency, locale)}` : ''}{' '}
                {r.cost_explorer ? `Cost Explorer ${formatMoney(r.cost_explorer.amount, r.currency, locale)}` : ''} ·{' '}
                <strong>{r.ok ? t('cbReconciled') : t('cbNotReconciled')}</strong>
              </li>
            ))}
          </ul>

          <h3>{t('cbVersions')}</h3>
          <table>
            <thead>
              <tr>
                <th>{t('cbVersion')}</th>
                <th>{t('cbKind')}</th>
                <th>{t('status')}</th>
                <th>{t('cbTotal')}</th>
                <th>{t('cbHash')}</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {data.versions.map((v) => (
                <tr key={v.version}>
                  <td>v{v.version}</td>
                  <td>{v.kind === 'close' ? t('cbClose') : t('cbRestate')}</td>
                  <td>{v.status}</td>
                  <td className="num">{v.totals.map((x) => formatMoney(x.total, x.currency, locale)).join('; ')}</td>
                  <td>
                    <code title={v.content_hash}>{v.content_hash.slice(0, 12)}</code>
                  </td>
                  <td>
                    {v.status === 'approved' && (
                      <>
                        <a href={journalURL(data.billing_period, v.version)}>{t('cbJournal')}</a>
                        {v.kind === 'restatement' && (
                          <>
                            {' · '}
                            <a href={journalURL(data.billing_period, v.version, true)}>{t('cbDeltaJournal')}</a>
                          </>
                        )}
                      </>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>

          {canManage && data.ended && !pending && (
            <form
              className="toolbar"
              onSubmit={(e) => {
                e.preventDefault()
                run(requestPeriodVersion(data.billing_period, data.status === 'locked' ? 'restatement' : 'close', reason, override))
              }}
            >
              <input aria-label={t('cbReason')} placeholder={t('cbReason')} value={reason} onChange={(e) => setReason(e.target.value)} />
              {data.reconciliation.some((r) => !r.ok) && (
                <input aria-label={t('cbOverride')} placeholder={t('cbOverride')} value={override} onChange={(e) => setOverride(e.target.value)} />
              )}
              <button type="submit">{data.status === 'locked' ? t('cbRequestRestatement') : t('cbRequestClose')}</button>
            </form>
          )}
          {pending && <p className="muted">{t('cbPendingApproval')}</p>}

          <h3>{t('cbAdjustments')}</h3>
          <ul>
            {data.adjustments.map((a) => (
              <li key={a.adjustment_id}>
                {center(a.cost_center_id)}: {formatMoney(a.amount, a.currency, locale)} — {a.reason} ({a.created_by_email})
                {canManage && !a.used && (
                  <button type="button" onClick={() => run(deleteAdjustment(a.adjustment_id))}>
                    {t('delete')}
                  </button>
                )}
              </li>
            ))}
          </ul>
          {canManage && (
            <AdjustmentForm t={t} centers={centers} onSubmit={(a) => run(addAdjustment(data.billing_period, a))} />
          )}
          {canManage && <InvoiceForm t={t} onSubmit={(inv) => run(saveInvoice(data.billing_period, inv))} />}
        </>
      )}

      {canManage && <CostCenterEditor key={JSON.stringify(mapping)} t={t} centers={centers} mapping={mapping} onSave={run} />}
    </section>
  )
}

function AdjustmentForm({
  t,
  centers,
  onSubmit,
}: {
  t: (key: MessageKey) => string
  centers: CostCenter[]
  onSubmit: (a: { cost_center_id: string; currency: string; amount: string; reason: string }) => void
}) {
  const [cc, setCC] = useState('')
  const [amount, setAmount] = useState('')
  const [currency, setCurrency] = useState('USD')
  const [reason, setReason] = useState('')
  return (
    <form
      className="toolbar"
      aria-label={t('cbAddAdjustment')}
      onSubmit={(e) => {
        e.preventDefault()
        onSubmit({ cost_center_id: cc, currency, amount, reason })
      }}
    >
      <select aria-label={t('cbCostCenter')} value={cc} onChange={(e) => setCC(e.target.value)} required>
        <option value="" />
        {centers
          .filter((c) => c.active)
          .map((c) => (
            <option key={c.cost_center_id} value={c.cost_center_id}>
              {c.cost_center_id} {c.name}
            </option>
          ))}
      </select>
      <input aria-label={t('cbAmount')} placeholder="-120.50" pattern="-?[0-9]+(\.[0-9]+)?" value={amount} onChange={(e) => setAmount(e.target.value)} required />
      <input aria-label={t('cbCurrency')} size={4} value={currency} onChange={(e) => setCurrency(e.target.value.toUpperCase())} required />
      <input aria-label={t('cbReason')} placeholder={t('cbReason')} value={reason} onChange={(e) => setReason(e.target.value)} required />
      <button type="submit">{t('cbAddAdjustment')}</button>
    </form>
  )
}

function InvoiceForm({
  t,
  onSubmit,
}: {
  t: (key: MessageKey) => string
  onSubmit: (inv: { source_id: string; invoice_ref: string; currency: string; amount: string }) => void
}) {
  const [source, setSource] = useState('')
  const [ref, setRef] = useState('')
  const [amount, setAmount] = useState('')
  const [currency, setCurrency] = useState('USD')
  return (
    <form
      className="toolbar"
      aria-label={t('cbAddInvoice')}
      onSubmit={(e) => {
        e.preventDefault()
        onSubmit({ source_id: source, invoice_ref: ref, currency, amount })
      }}
    >
      <input aria-label={t('cbSource')} placeholder={t('cbSource')} value={source} onChange={(e) => setSource(e.target.value)} required />
      <input aria-label={t('cbInvoiceRef')} placeholder={t('cbInvoiceRef')} value={ref} onChange={(e) => setRef(e.target.value)} required />
      <input aria-label={t('cbAmount')} pattern="-?[0-9]+(\.[0-9]+)?" value={amount} onChange={(e) => setAmount(e.target.value)} required />
      <input aria-label={t('cbCurrency')} size={4} value={currency} onChange={(e) => setCurrency(e.target.value.toUpperCase())} required />
      <button type="submit">{t('cbAddInvoice')}</button>
    </form>
  )
}

function CostCenterEditor({
  t,
  centers,
  mapping,
  onSave,
}: {
  t: (key: MessageKey) => string
  centers: CostCenter[]
  mapping: ChargebackMapping | null
  onSave: (p: Promise<unknown>) => void
}) {
  const [id, setID] = useState('')
  const [name, setName] = useState('')
  const [gl, setGL] = useState('')
  // The parent remounts this form (key) when the stored mapping changes.
  const [dimension, setDimension] = useState(mapping?.dimension ?? 'sub_account_id')
  const [pairs, setPairs] = useState(() => (mapping?.values ?? []).map((v) => `${v.value}=${v.cost_center_id}`).join('\n'))
  return (
    <>
      <h3>{t('cbCostCenters')}</h3>
      <ul>
        {centers.map((c) => (
          <li key={c.cost_center_id}>
            <code>{c.cost_center_id}</code> {c.name} {c.gl_account && `· GL ${c.gl_account}`} {!c.active && `(${t('cbInactive')})`}
          </li>
        ))}
      </ul>
      <form
        className="toolbar"
        aria-label={t('cbAddCostCenter')}
        onSubmit={(e) => {
          e.preventDefault()
          onSave(saveCostCenter({ cost_center_id: id, name, gl_account: gl, active: true }))
        }}
      >
        <input aria-label={t('cbCostCenterID')} placeholder={t('cbCostCenterID')} value={id} onChange={(e) => setID(e.target.value)} required />
        <input aria-label={t('cbName')} placeholder={t('cbName')} value={name} onChange={(e) => setName(e.target.value)} required />
        <input aria-label={t('cbGLAccount')} placeholder={t('cbGLAccount')} value={gl} onChange={(e) => setGL(e.target.value)} />
        <button type="submit">{t('save')}</button>
      </form>
      <form
        aria-label={t('cbMapping')}
        onSubmit={(e) => {
          e.preventDefault()
          const values = pairs
            .split('\n')
            .map((l) => l.trim())
            .filter(Boolean)
            .map((l) => {
              const [value = '', cc = ''] = l.split('=')
              return { value: value.trim(), cost_center_id: cc.trim() }
            })
          onSave(setChargebackMapping({ dimension, values }))
        }}
      >
        <label>
          {t('cbDimension')} <input value={dimension} onChange={(e) => setDimension(e.target.value)} placeholder="sub_account_id | tag:<key>" />
        </label>
        <label>
          {t('cbMappingHint')}
          <textarea rows={5} value={pairs} onChange={(e) => setPairs(e.target.value)} />
        </label>
        <button type="submit">{t('save')}</button>
      </form>
    </>
  )
}
