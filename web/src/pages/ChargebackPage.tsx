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
import { Icon } from '../components/Icon'
import { Badge, Card, EmptyState, Field, MonthStepper, Notice, PageHeader, ShareBar, Stat, StatusBadge, TabPanel, Tabs, type T } from '../components/ui'
import { addMonths, formatMoney, monthOf, sharePercent, shortDateTime } from '../format'
import type { Locale } from '../i18n'

type Props = { locale: Locale; t: T; permissions: string[] }
type Tab = 'allocation' | 'adjustments' | 'setup'

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

// ChargebackPage closes billing periods into immutable versions (F13).
export function ChargebackPage({ locale, t, permissions }: Props) {
  const canManage = permissions.includes('chargeback:manage')
  const [month, setMonth] = useState(() => addMonths(monthOf(new Date()), -1))
  const [tab, setTab] = useState<Tab>('allocation')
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
  const centerName = (id: string) => centers.find((c) => c.cost_center_id === id)?.name ?? ''
  const center = (id: string) => (id === '' ? t('cbUnallocated') : `${id} ${centerName(id)}`)
  const pending = data?.versions.some((v) => v.status === 'pending') ?? false
  const totals = data?.preview_totals[0]

  const tabs = [
    { id: 'allocation' as const, label: t('cbTabAllocation'), icon: 'chargeback' as const },
    { id: 'adjustments' as const, label: t('cbTabAdjustments'), icon: 'layers' as const, count: data?.adjustments.length ?? 0 },
    ...(canManage ? [{ id: 'setup' as const, label: t('cbTabSetup'), icon: 'building' as const }] : []),
  ]

  return (
    <section aria-labelledby="chargeback-title" className="page">
      <PageHeader id="chargeback-title" title={t('navChargeback')} subtitle={t('subChargeback')} />
      <div className="filter-bar">
        <MonthStepper t={t} label={t('month')} value={month} onChange={setMonth} />
        {data && (
          <div className="meta">
            <Badge tone={data.status === 'locked' ? 'success' : 'warning'} dot>
              {data.status === 'locked' ? `${t('cbLocked')} v${data.current_version ?? ''}` : t('cbOpen')}
            </Badge>
            <span className="chip">
              {t('cbDimension')}: <strong>{data.dimension}</strong>
            </span>
          </div>
        )}
      </div>
      {notice && (
        <Notice tone="danger" role="alert">
          {notice}
        </Notice>
      )}

      <Tabs prefix="cb" label={t('navChargeback')} tabs={tabs} value={tab} onChange={setTab} />

      <TabPanel prefix="cb" id="allocation" active={tab === 'allocation'}>
        {data && totals && (
          <div className="grid stats">
            <Stat hero icon="chargeback" label={t('metric_billed_cost')} value={formatMoney(totals.billed_cost, totals.currency, locale)} />
            <Stat icon="layers" label={t('cbAllocatedTotal')} value={formatMoney(totals.total, totals.currency, locale)} />
            <Stat icon="alert" label={t('cbUnallocatedAmount')} value={formatMoney(totals.unallocated, totals.currency, locale)} />
          </div>
        )}
        {data && (
          <>
            <Card icon="chargeback" title={data.status === 'locked' ? t('cbCurrentData') : t('cbPreview')} className="flush">
              <div className="table-wrap">
                <table>
                  <thead>
                    <tr>
                      <th>{t('cbCostCenter')}</th>
                      <th className="num">{t('cbUsage')}</th>
                      <th className="num">{t('cbAdjustments')}</th>
                      <th className="num">{t('cbTotal')}</th>
                      <th>{t('cbShare')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {data.preview.map((c) => {
                      const sum = data.preview_totals.find((x) => x.currency === c.currency)?.total ?? c.total
                      return (
                        <tr key={`${c.cost_center_id}/${c.currency}`}>
                          <td className="cell-main">{center(c.cost_center_id)}</td>
                          <td className="num">{formatMoney(c.usage, c.currency, locale)}</td>
                          <td className="num">{formatMoney(c.adjustments, c.currency, locale)}</td>
                          <td className="num cell-main">{formatMoney(c.total, c.currency, locale)}</td>
                          <td>
                            <div className="progress-cell">
                              <ShareBar percent={sharePercent(c.total, sum)} tone={c.cost_center_id === '' ? 'warning' : 'accent'} />
                            </div>
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
            </Card>
            {data.drift.length > 0 && (
              <Notice tone="warning" role="status">
                {t('cbDrift')}: {data.drift.map((d) => `${formatMoney(d.difference, d.currency, locale)}`).join('; ')}
              </Notice>
            )}

            <div className="grid side">
              <Card icon="shieldCheck" title={t('cbReconciliation')}>
                {data.reconciliation.length === 0 ? (
                  <EmptyState icon="shieldCheck" title={t('noReconciliation')} />
                ) : (
                  <ul className="item-list">
                    {data.reconciliation.map((r) => (
                      <li key={`${r.source_id}/${r.currency}`}>
                        <div>
                          <span className="cell-main">{r.source_id}</span>
                          <span className="cell-sub">
                            {formatMoney(r.mart_billed_cost, r.currency, locale)}
                            {r.invoice ? ` · ${t('cbInvoice')} ${formatMoney(r.invoice.amount, r.currency, locale)}` : ''}
                            {r.cost_explorer ? ` · Cost Explorer ${formatMoney(r.cost_explorer.amount, r.currency, locale)}` : ''}
                          </span>
                        </div>
                        <Badge tone={r.ok ? 'success' : 'danger'} dot>
                          {r.ok ? t('cbReconciled') : t('cbNotReconciled')}
                        </Badge>
                      </li>
                    ))}
                  </ul>
                )}
              </Card>

              <Card
                icon="lock"
                title={t('cbVersions')}
                className="flush"
                footer={
                  (canManage && data.ended && !pending) || pending ? (
                    <>
                      {canManage && data.ended && !pending && (
                        <form
                          className="inline-form"
                          onSubmit={(e) => {
                            e.preventDefault()
                            run(requestPeriodVersion(data.billing_period, data.status === 'locked' ? 'restatement' : 'close', reason, override))
                          }}
                        >
                          <Field label={t('cbReason')} grow>
                            <input value={reason} onChange={(e) => setReason(e.target.value)} />
                          </Field>
                          {data.reconciliation.some((r) => !r.ok) && (
                            <Field label={t('cbOverride')} grow>
                              <input value={override} onChange={(e) => setOverride(e.target.value)} />
                            </Field>
                          )}
                          <button type="submit" className="primary">
                            <Icon name="lock" />
                            {data.status === 'locked' ? t('cbRequestRestatement') : t('cbRequestClose')}
                          </button>
                        </form>
                      )}
                      {pending && <p className="muted">{t('cbPendingApproval')}</p>}
                    </>
                  ) : undefined
                }
              >
                <div className="table-wrap">
                  <table>
                    <thead>
                      <tr>
                        <th>{t('cbVersion')}</th>
                        <th>{t('status')}</th>
                        <th className="num">{t('cbTotal')}</th>
                        <th>{t('cbHash')}</th>
                        <th />
                      </tr>
                    </thead>
                    <tbody>
                      {data.versions.map((v) => (
                        <tr key={v.version}>
                          <td>
                            <span className="cell-main">v{v.version}</span>
                            <span className="cell-sub">
                              {v.kind === 'close' ? t('cbClose') : t('cbRestate')} · {shortDateTime(v.requested_at, locale)}
                            </span>
                          </td>
                          <td>
                            <StatusBadge t={t} status={v.status} />
                          </td>
                          <td className="num">{v.totals.map((x) => formatMoney(x.total, x.currency, locale)).join('; ')}</td>
                          <td>
                            <code title={v.content_hash}>{v.content_hash.slice(0, 12)}</code>
                          </td>
                          <td className="actions">
                            {v.status === 'approved' && (
                              <>
                                <a className="btn sm" href={journalURL(data.billing_period, v.version)}>
                                  <Icon name="download" size={14} />
                                  {t('cbJournal')}
                                </a>
                                {v.kind === 'restatement' && (
                                  <a className="btn sm" href={journalURL(data.billing_period, v.version, true)}>
                                    <Icon name="download" size={14} />
                                    {t('cbDeltaJournal')}
                                  </a>
                                )}
                              </>
                            )}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </Card>
            </div>
          </>
        )}
      </TabPanel>

      <TabPanel prefix="cb" id="adjustments" active={tab === 'adjustments'}>
        {data && (
          <div className="grid two">
            <Card icon="layers" title={t('cbAdjustments')}>
              {data.adjustments.length === 0 ? (
                <EmptyState icon="layers" title={t('cbNoAdjustments')} />
              ) : (
                <ul className="item-list">
                  {data.adjustments.map((a) => (
                    <li key={a.adjustment_id}>
                      <div>
                        <span className="cell-main">
                          {center(a.cost_center_id)}: {formatMoney(a.amount, a.currency, locale)}
                        </span>
                        <span className="cell-sub">
                          {a.reason} · {a.created_by_email}
                        </span>
                      </div>
                      {canManage && !a.used && (
                        <button type="button" className="sm danger" onClick={() => run(deleteAdjustment(a.adjustment_id))}>
                          <Icon name="trash" size={14} />
                          {t('delete')}
                        </button>
                      )}
                    </li>
                  ))}
                </ul>
              )}
              {canManage && <AdjustmentForm t={t} centers={centers} onSubmit={(a) => run(addAdjustment(data.billing_period, a))} />}
            </Card>
            <Card icon="file" title={t('cbInvoices')}>
              {data.invoices.length === 0 ? (
                <EmptyState icon="file" title={t('cbNoInvoices')} />
              ) : (
                <ul className="item-list">
                  {data.invoices.map((inv) => (
                    <li key={`${inv.source_id}/${inv.invoice_ref}`}>
                      <div>
                        <span className="cell-main">{inv.invoice_ref}</span>
                        <span className="cell-sub">{inv.source_id}</span>
                      </div>
                      <span className="cell-main">{formatMoney(inv.amount, inv.currency, locale)}</span>
                    </li>
                  ))}
                </ul>
              )}
              {canManage && <InvoiceForm t={t} onSubmit={(inv) => run(saveInvoice(data.billing_period, inv))} />}
            </Card>
          </div>
        )}
      </TabPanel>

      {canManage && (
        <TabPanel prefix="cb" id="setup" active={tab === 'setup'}>
          <CostCenterEditor key={JSON.stringify(mapping)} t={t} centers={centers} mapping={mapping} onSave={run} />
        </TabPanel>
      )}
    </section>
  )
}

function AdjustmentForm({
  t,
  centers,
  onSubmit,
}: {
  t: T
  centers: CostCenter[]
  onSubmit: (a: { cost_center_id: string; currency: string; amount: string; reason: string }) => void
}) {
  const [cc, setCC] = useState('')
  const [amount, setAmount] = useState('')
  const [currency, setCurrency] = useState('USD')
  const [reason, setReason] = useState('')
  return (
    <form
      className="stack"
      aria-label={t('cbAddAdjustment')}
      onSubmit={(e) => {
        e.preventDefault()
        onSubmit({ cost_center_id: cc, currency, amount, reason })
      }}
    >
      <p className="section-title">{t('cbAddAdjustment')}</p>
      <div className="form-grid">
        <Field label={t('cbCostCenter')}>
          <select value={cc} onChange={(e) => setCC(e.target.value)} required>
            <option value="" />
            {centers
              .filter((c) => c.active)
              .map((c) => (
                <option key={c.cost_center_id} value={c.cost_center_id}>
                  {c.cost_center_id} {c.name}
                </option>
              ))}
          </select>
        </Field>
        <Field label={t('cbAmount')}>
          <input placeholder="-120.50" pattern="-?[0-9]+(\.[0-9]+)?" value={amount} onChange={(e) => setAmount(e.target.value)} required />
        </Field>
        <Field label={t('cbCurrency')}>
          <input value={currency} maxLength={3} onChange={(e) => setCurrency(e.target.value.toUpperCase())} required />
        </Field>
      </div>
      <Field label={t('cbReason')}>
        <input value={reason} onChange={(e) => setReason(e.target.value)} required />
      </Field>
      <div className="form-actions">
        <button type="submit" className="primary">
          <Icon name="plus" />
          {t('cbAddAdjustment')}
        </button>
      </div>
    </form>
  )
}

function InvoiceForm({ t, onSubmit }: { t: T; onSubmit: (inv: { source_id: string; invoice_ref: string; currency: string; amount: string }) => void }) {
  const [source, setSource] = useState('')
  const [ref, setRef] = useState('')
  const [amount, setAmount] = useState('')
  const [currency, setCurrency] = useState('USD')
  return (
    <form
      className="stack"
      aria-label={t('cbAddInvoice')}
      onSubmit={(e) => {
        e.preventDefault()
        onSubmit({ source_id: source, invoice_ref: ref, currency, amount })
      }}
    >
      <p className="section-title">{t('cbAddInvoice')}</p>
      <div className="form-grid">
        <Field label={t('cbSource')}>
          <input value={source} onChange={(e) => setSource(e.target.value)} required />
        </Field>
        <Field label={t('cbInvoiceRef')}>
          <input value={ref} onChange={(e) => setRef(e.target.value)} required />
        </Field>
        <Field label={t('cbAmount')}>
          <input pattern="-?[0-9]+(\.[0-9]+)?" value={amount} onChange={(e) => setAmount(e.target.value)} required />
        </Field>
        <Field label={t('cbCurrency')}>
          <input value={currency} maxLength={3} onChange={(e) => setCurrency(e.target.value.toUpperCase())} required />
        </Field>
      </div>
      <div className="form-actions">
        <button type="submit" className="primary">
          {t('cbAddInvoice')}
        </button>
      </div>
    </form>
  )
}

function CostCenterEditor({
  t,
  centers,
  mapping,
  onSave,
}: {
  t: T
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
    <div className="grid two">
      <Card icon="building" title={t('cbCostCenters')}>
        <ul className="item-list">
          {centers.map((c) => (
            <li key={c.cost_center_id}>
              <div>
                <span className="cell-main">
                  <code>{c.cost_center_id}</code> {c.name}
                </span>
                {c.gl_account && <span className="cell-sub">GL {c.gl_account}</span>}
              </div>
              {!c.active && <Badge>{t('cbInactive')}</Badge>}
            </li>
          ))}
        </ul>
        <form
          className="stack"
          aria-label={t('cbAddCostCenter')}
          onSubmit={(e) => {
            e.preventDefault()
            onSave(saveCostCenter({ cost_center_id: id, name, gl_account: gl, active: true }))
          }}
        >
          <p className="section-title">{t('cbAddCostCenter')}</p>
          <div className="form-grid">
            <Field label={t('cbCostCenterID')}>
              <input value={id} onChange={(e) => setID(e.target.value)} required />
            </Field>
            <Field label={t('cbName')}>
              <input value={name} onChange={(e) => setName(e.target.value)} required />
            </Field>
            <Field label={t('cbGLAccount')}>
              <input value={gl} onChange={(e) => setGL(e.target.value)} />
            </Field>
          </div>
          <div className="form-actions">
            <button type="submit" className="primary">
              {t('save')}
            </button>
          </div>
        </form>
      </Card>
      <Card icon="layers" title={t('cbMapping')}>
        <form
          className="stack"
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
          <Field label={t('cbDimension')} hint="sub_account_id | tag:<key>">
            <input value={dimension} onChange={(e) => setDimension(e.target.value)} />
          </Field>
          <Field label={t('cbMappingHint')}>
            <textarea rows={8} value={pairs} onChange={(e) => setPairs(e.target.value)} />
          </Field>
          <div className="form-actions">
            <button type="submit" className="primary">
              {t('save')}
            </button>
          </div>
        </form>
      </Card>
    </div>
  )
}
