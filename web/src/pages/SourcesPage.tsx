import { useEffect, useState, type FormEvent } from 'react'

import {
  checkSource,
  createSource,
  getConflicts,
  getProviders,
  getSourceCoverage,
  listSnapshots,
  listSources,
  reloadSource,
  setAuthority,
  setSourceEnabled,
  type CoverageCells,
  type ProviderList,
  type ProviderName,
  type SnapshotList,
  type Source,
  type SourceConflicts,
  type SourceInput,
} from '../api/client'
import { Icon } from '../components/Icon'
import { PolicyTab, RatesTab } from './GovernancePanels'
import { Badge, Card, EmptyState, Field, Loading, Menu, Notice, PageHeader, Segmented, StatusBadge, TabPanel, Tabs, type T } from '../components/ui'
import { formatMoney, shortDateTime } from '../format'
import type { Locale, MessageKey } from '../i18n'

type Props = { locale: Locale; t: T; permissions: readonly string[] }
type Tab = 'providers' | 'sources' | 'conflicts' | 'policy' | 'rates' | 'add'

const message = (err: unknown) => (err instanceof Error ? err.message : String(err))
const providerKey = (p: string) => `prov_${p}` as MessageKey

export function SourcesPage({ locale, t, permissions }: Props) {
  const canRead = permissions.includes('sources:read')
  const canManage = permissions.includes('sources:manage')
  const canRun = permissions.includes('ingest:run')
  const canGovern = permissions.includes('governance:manage')
  const canRates = permissions.includes('fx:manage')
  const [tab, setTab] = useState<Tab>('providers')
  const [reload, setReload] = useState(0)
  const tabs = [
    { id: 'providers' as const, label: t('tabProviders'), icon: 'cloud' as const },
    ...(canRead ? [{ id: 'sources' as const, label: t('tabSources'), icon: 'layers' as const }] : []),
    ...(canRead ? [{ id: 'conflicts' as const, label: t('tabConflicts'), icon: 'alert' as const }] : []),
    ...(canRead ? [{ id: 'policy' as const, label: t('tabPolicy'), icon: 'shieldCheck' as const }] : []),
    { id: 'rates' as const, label: t('tabRates'), icon: 'chargeback' as const },
    ...(canManage ? [{ id: 'add' as const, label: t('tabAddSource'), icon: 'plus' as const }] : []),
  ]
  return (
    <section aria-labelledby="sources-title" className="page">
      <PageHeader id="sources-title" title={t('navSources')} subtitle={t('subSources')} />
      <Tabs prefix="sources" label={t('navSources')} tabs={tabs} value={tab} onChange={setTab} />
      <TabPanel prefix="sources" id="providers" active={tab === 'providers'}>
        <ProvidersTab locale={locale} t={t} reload={reload} />
      </TabPanel>
      {canRead && (
        <TabPanel prefix="sources" id="sources" active={tab === 'sources'}>
          {tab === 'sources' && <SourcesTab locale={locale} t={t} canManage={canManage} canRun={canRun} reload={reload} onChange={() => setReload((n) => n + 1)} />}
        </TabPanel>
      )}
      {canRead && (
        <TabPanel prefix="sources" id="conflicts" active={tab === 'conflicts'}>
          {tab === 'conflicts' && <ConflictsTab locale={locale} t={t} canManage={canManage} />}
        </TabPanel>
      )}
      {canRead && (
        <TabPanel prefix="sources" id="policy" active={tab === 'policy'}>
          {tab === 'policy' && <PolicyTab locale={locale} t={t} canManage={canGovern} />}
        </TabPanel>
      )}
      <TabPanel prefix="sources" id="rates" active={tab === 'rates'}>
        {tab === 'rates' && <RatesTab locale={locale} t={t} canManage={canRates} />}
      </TabPanel>
      {canManage && (
        <TabPanel prefix="sources" id="add" active={tab === 'add'}>
          <AddSourceTab t={t} onCreated={() => setReload((n) => n + 1)} />
        </TabPanel>
      )}
    </section>
  )
}

// ProvidersTab shows every provider, its state for the tenant and what it
// supports, so "not connected" is never mistaken for a zero cost.
export function ProvidersTab({ locale, t, reload }: { locale: Locale; t: T; reload: number }) {
  const [data, setData] = useState<ProviderList | null>(null)
  const [error, setError] = useState('')
  useEffect(() => {
    const controller = new AbortController()
    getProviders(controller.signal)
      .then(setData)
      .catch((err: unknown) => controller.signal.aborted || setError(message(err)))
    return () => controller.abort()
  }, [reload])
  if (error) return <Notice tone="danger" role="alert">{error}</Notice>
  if (!data) return <Loading label={t('loading')} />
  return (
    <div className="grid three">
      {data.providers.map((d) => {
        const st = data.status.find((s) => s.provider === d.name)
        return (
          <Card key={d.name} icon="cloud" title={t(providerKey(d.name))} actions={<StatusBadge t={t} status={st?.status ?? 'not_connected'} />}>
            <dl className="kv" data-testid={`provider-${d.name}`}>
              <dt>{t('sourcesCount')}</dt>
              <dd>{st?.sources ?? 0}</dd>
              <dt>{t('dataThrough')}</dt>
              <dd>{st?.data_through || '-'}</dd>
              <dt>{t('lastSuccess')}</dt>
              <dd>{st?.last_success_at ? shortDateTime(st.last_success_at, locale) : '-'}</dd>
              <dt>{t('reconciliation')}</dt>
              <dd>
                <StatusBadge t={t} status={st?.reconciliation ?? 'not_reconciled'} />
              </dd>
            </dl>
            {st && st.messages.length > 0 && (
              <Notice tone="warning">
                {st.messages.slice(0, 3).map((m) => (
                  <span key={m} className="block">
                    {m}
                  </span>
                ))}
              </Notice>
            )}
            <details className="disclosure">
              <summary>{t('capabilities')}</summary>
              <ul className="capabilities">
                {Object.entries(d.capabilities).map(([cap, s]) => (
                  <li key={cap} title={s.detail}>
                    <Badge tone={s.supported ? 'success' : 'neutral'}>{s.supported ? t('supported') : t('notSupported')}</Badge>{' '}
                    <strong>{t(`cap_${cap}` as MessageKey)}</strong>
                    <span className="muted"> {s.detail}</span>
                  </li>
                ))}
              </ul>
            </details>
          </Card>
        )
      })}
    </div>
  )
}

function SourcesTab({
  locale,
  t,
  canManage,
  canRun,
  reload,
  onChange,
}: {
  locale: Locale
  t: T
  canManage: boolean
  canRun: boolean
  reload: number
  onChange: () => void
}) {
  const [sources, setSources] = useState<Source[] | null>(null)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [selected, setSelected] = useState<string>('')
  const [reloading, setReloading] = useState<Source | null>(null)

  useEffect(() => {
    const controller = new AbortController()
    listSources(controller.signal)
      .then((l) => setSources(l.sources))
      .catch((err: unknown) => controller.signal.aborted || setError(message(err)))
    return () => controller.abort()
  }, [reload])

  if (error) return <Notice tone="danger" role="alert">{error}</Notice>
  if (!sources) return <Loading label={t('loading')} />
  if (sources.length === 0) {
    return (
      <Card>
        <EmptyState icon="cloud" title={t('noSources')} />
      </Card>
    )
  }
  const act = (p: Promise<unknown>, ok: string) =>
    p.then(() => {
      setNotice(ok)
      onChange()
    }).catch((err: unknown) => setNotice(message(err)))
  const current = sources.find((s) => s.id === selected)
  return (
    <>
      {notice && <Notice role="status">{notice}</Notice>}
      <Card>
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                <th>{t('sourceName')}</th>
                <th>{t('provider')}</th>
                <th>{t('scope')}</th>
                <th>{t('health')}</th>
                <th>{t('dataThrough')}</th>
                <th>{t('reconciliation')}</th>
                <th aria-label={t('actions')} />
              </tr>
            </thead>
            <tbody>
              {sources.map((s) => (
                <tr key={s.id} aria-selected={s.id === selected}>
                  <td>
                    <button type="button" className="link" onClick={() => setSelected(s.id === selected ? '' : s.id)}>
                      {s.name}
                    </button>
                    <span className="cell-sub mono">{s.id}</span>
                  </td>
                  <td>{t(providerKey(s.provider))}</td>
                  <td>
                    <span className="muted">{s.scope_type || '-'}</span>
                  </td>
                  <td title={s.health.message ?? ''}>
                    <StatusBadge t={t} status={s.health.status} />
                  </td>
                  <td>{s.health.data_through ?? '-'}</td>
                  <td>
                    {s.reconciliation.length === 0 ? (
                      <StatusBadge t={t} status="not_reconciled" />
                    ) : (
                      s.reconciliation.map((r) => (
                        <span key={r.reference} title={`${r.reference} (${r.assurance}) ${r.message ?? ''}`}>
                          <StatusBadge t={t} status={r.reconciled ? 'reconciled' : r.status === 'passed' ? 'cross_checked' : r.status} />
                        </span>
                      ))
                    )}
                  </td>
                  <td>
                    {(canRun || canManage) && (
                      <Menu
                        label={t('actions')}
                        trigger={<Icon name="more" />}
                        items={[
                          ...(canRun
                            ? [
                                { label: t('checkConnection'), icon: 'shieldCheck' as const, onSelect: () => act(checkSource(s.id), t('checkQueued')) },
                                { label: t('reloadSource'), icon: 'refresh' as const, onSelect: () => setReloading(s) },
                              ]
                            : []),
                          ...(canManage
                            ? [
                                {
                                  label: s.enabled ? t('disableSource') : t('enableSource'),
                                  icon: 'play' as const,
                                  danger: s.enabled,
                                  onSelect: () => act(setSourceEnabled(s.id, !s.enabled), statusOf(t, s.enabled ? 'disabled' : 'active')),
                                },
                              ]
                            : []),
                        ]}
                      />
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </Card>
      {reloading && (
        <ReloadForm
          t={t}
          source={reloading}
          onCancel={() => setReloading(null)}
          onDone={(ok) => {
            setReloading(null)
            setNotice(ok)
          }}
        />
      )}
      {current && <SourceDetail locale={locale} t={t} source={current} />}
    </>
  )
}

function statusOf(t: T, status: string) {
  return t(`st_${status}` as MessageKey)
}

function ReloadForm({ t, source, onCancel, onDone }: { t: T; source: Source; onCancel: () => void; onDone: (msg: string) => void }) {
  const [reason, setReason] = useState('')
  const [period, setPeriod] = useState('')
  const [error, setError] = useState('')
  const submit = (e: FormEvent) => {
    e.preventDefault()
    reloadSource(source.id, reason, period)
      .then(() => onDone(t('reloadQueued')))
      .catch((err: unknown) => setError(message(err)))
  }
  return (
    <Card title={`${t('reloadSource')}: ${source.name}`}>
      <form className="inline-form" onSubmit={submit}>
        <Field label={t('reloadPeriod')}>
          <input type="month" value={period} onChange={(e) => setPeriod(e.target.value)} />
        </Field>
        <Field label={t('reloadReason')} grow>
          <input required minLength={3} maxLength={1000} value={reason} onChange={(e) => setReason(e.target.value)} />
        </Field>
        <button type="submit" className="primary">
          {t('reloadSource')}
        </button>
        <button type="button" onClick={onCancel}>
          {t('cancel')}
        </button>
      </form>
      {error && <Notice tone="danger" role="alert">{error}</Notice>}
    </Card>
  )
}

function Trust({ t, source }: { t: T; source: Source }) {
  const id = source.identity
  if (id.method === 'local') return null
  return (
    <dl className="kv" data-testid="trust">
      {id.external_id && (
        <>
          <dt>{t('trustExternalId')}</dt>
          <dd className="mono">{id.external_id}</dd>
        </>
      )}
      {id.issuer && (
        <>
          <dt>{t('trustIssuer')}</dt>
          <dd className="mono">{id.issuer}</dd>
        </>
      )}
      {id.subject && (
        <>
          <dt>{t('trustSubject')}</dt>
          <dd className="mono">{id.subject}</dd>
        </>
      )}
      {id.audience && (
        <>
          <dt>{t('trustAudience')}</dt>
          <dd className="mono">{id.audience}</dd>
        </>
      )}
    </dl>
  )
}

function SourceDetail({ locale, t, source }: { locale: Locale; t: T; source: Source }) {
  const [snaps, setSnaps] = useState<SnapshotList | null>(null)
  const [cells, setCells] = useState<CoverageCells | null>(null)
  const [error, setError] = useState('')
  useEffect(() => {
    const controller = new AbortController()
    Promise.all([listSnapshots(source.id, controller.signal), getSourceCoverage(source.id, controller.signal)])
      .then(([s, c]) => {
        setSnaps(s)
        setCells(c)
      })
      .catch((err: unknown) => controller.signal.aborted || setError(message(err)))
    return () => controller.abort()
  }, [source.id])
  return (
    <div className="grid two">
      <Card icon="shieldCheck" title={t('trustTitle')} subtitle={source.location}>
        <Trust t={t} source={source} />
        {source.health.message && <Notice tone={source.health.status === 'ok' ? 'info' : 'warning'}>{source.health.message}</Notice>}
      </Card>
      <Card icon="layers" title={t('coverageCells')}>
        {error && <Notice tone="danger" role="alert">{error}</Notice>}
        {!cells && !error && <Loading label={t('loading')} />}
        {cells && (
          <div className="table-wrap">
            <table className="table compact">
              <thead>
                <tr>
                  <th>{t('month')}</th>
                  <th>{t('subAccount')}</th>
                  <th>{t('st_published')}</th>
                  <th className="num">{t('metric_billed_cost')}</th>
                </tr>
              </thead>
              <tbody>
                {cells.cells.slice(0, 30).map((c) => (
                  <tr key={`${c.billing_period}|${c.billing_account_id}|${c.sub_account_id}|${c.currency}`}>
                    <td>{c.billing_period}</td>
                    <td className="mono">{c.sub_account_id || '-'}</td>
                    <td>
                      <StatusBadge t={t} status={c.status} />
                      {c.owner_source_id && <span className="muted"> {c.owner_source_id}</span>}
                    </td>
                    <td className="num">{formatMoney(c.billed_cost, c.currency, locale)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      <Card icon="calendar" title={t('snapshots')} className="span-two">
        {!snaps && !error && <Loading label={t('loading')} />}
        {snaps && (
          <div className="table-wrap">
            <table className="table compact">
              <thead>
                <tr>
                  <th>{t('month')}</th>
                  <th>{t('delivery')}</th>
                  <th>{t('schema')}</th>
                  <th className="num">{t('rows')}</th>
                  <th>{t('st_published')}</th>
                  <th>{t('checks')}</th>
                </tr>
              </thead>
              <tbody>
                {snaps.snapshots.map((s) => {
                  const failed = s.checks.filter((c) => c.status !== 'pass')
                  return (
                    <tr key={s.id}>
                      <td>{s.billing_period}</td>
                      <td className="mono" title={s.delivery_id}>
                        {s.delivery_id.slice(0, 18)}
                      </td>
                      <td>{s.schema_version}</td>
                      <td className="num">{s.rows_read ?? s.source_rows ?? '-'}</td>
                      <td title={s.status_reason ?? ''}>
                        <StatusBadge t={t} status={s.status} />
                      </td>
                      <td>
                        {failed.length === 0 ? (
                          <StatusBadge t={t} status="pass" />
                        ) : (
                          failed.map((c) => (
                            <span key={c.name} title={c.detail}>
                              <StatusBadge t={t} status={c.status} /> {c.name}
                            </span>
                          ))
                        )}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </Card>
    </div>
  )
}

function ConflictsTab({ locale, t, canManage }: { locale: Locale; t: T; canManage: boolean }) {
  const [data, setData] = useState<SourceConflicts | null>(null)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [reason, setReason] = useState('')
  const [round, setRound] = useState(0)
  useEffect(() => {
    const controller = new AbortController()
    getConflicts(controller.signal)
      .then(setData)
      .catch((err: unknown) => controller.signal.aborted || setError(message(err)))
    return () => controller.abort()
  }, [round])
  if (error) return <Notice tone="danger" role="alert">{error}</Notice>
  if (!data) return <Loading label={t('loading')} />
  const choose = (provider: ProviderName, billing: string, sub: string, source: string) =>
    setAuthority({ provider, billing_account_id: billing, sub_account_id: sub, source_id: source, reason })
      .then(() => {
        setNotice(t('authoritySaved'))
        setRound((n) => n + 1)
      })
      .catch((err: unknown) => setNotice(message(err)))
  return (
    <>
      <Notice>{t('conflictsHint')}</Notice>
      {notice && <Notice role="status">{notice}</Notice>}
      <Card icon="alert" title={t('tabConflicts')}>
        {data.conflicts.length === 0 ? (
          <EmptyState icon="check" title={t('noConflicts')} />
        ) : (
          <>
            {canManage && (
              <Field label={t('authorityReason')} grow>
                <input value={reason} minLength={3} onChange={(e) => setReason(e.target.value)} />
              </Field>
            )}
            <div className="table-wrap">
              <table className="table compact">
                <thead>
                  <tr>
                    <th>{t('month')}</th>
                    <th>{t('provider')}</th>
                    <th>{t('subAccount')}</th>
                    <th>{t('tabSources')}</th>
                    <th className="num">{t('metric_billed_cost')}</th>
                    <th aria-label={t('actions')} />
                  </tr>
                </thead>
                <tbody>
                  {data.conflicts.map((c) => (
                    <tr key={`${c.source_id}|${c.billing_period}|${c.sub_account_id}|${c.currency}`}>
                      <td>{c.billing_period}</td>
                      <td>{t(providerKey(c.provider))}</td>
                      <td className="mono">{c.sub_account_id}</td>
                      <td>
                        {c.source_id} / <span className="muted">{t('publishingSource')}: {c.owner_source_id}</span>
                      </td>
                      <td className="num">{formatMoney(c.billed_cost, c.currency, locale)}</td>
                      <td>
                        {canManage && (
                          <button type="button" disabled={reason.trim().length < 3} onClick={() => choose(c.provider, c.billing_account_id, c.sub_account_id, c.source_id)}>
                            {t('setAuthority')}
                          </button>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </>
        )}
      </Card>
      {data.authorities.length > 0 && (
        <Card title={t('authorities')}>
          <ul className="feed">
            {data.authorities.map((a) => (
              <li key={`${a.provider}|${a.billing_account_id}|${a.sub_account_id ?? ''}`}>
                <strong>{a.source_id}</strong> · {t(providerKey(a.provider))} {a.billing_account_id} {a.sub_account_id}
                <span className="muted"> {a.reason}</span>
              </li>
            ))}
          </ul>
        </Card>
      )}
    </>
  )
}

type Draft = Record<string, string>

const fieldsOf: Record<ProviderName, { key: string; label: MessageKey; required?: boolean }[]> = {
  aws: [
    { key: 'export_uri', label: 'f_export_uri', required: true },
    { key: 'role_arn', label: 'f_role_arn', required: true },
    { key: 'region', label: 'f_region' },
  ],
  azure: [
    { key: 'entra_tenant_id', label: 'f_entra_tenant', required: true },
    { key: 'client_id', label: 'f_client_id', required: true },
    { key: 'storage_account', label: 'f_storage_account', required: true },
    { key: 'container', label: 'f_container', required: true },
    { key: 'root_path', label: 'f_root_path' },
    { key: 'export_name', label: 'f_export_name', required: true },
    { key: 'billing_scope', label: 'f_billing_scope', required: true },
    { key: 'storage_region', label: 'f_storage_region' },
  ],
  gcp: [
    { key: 'billing_account_id', label: 'f_billing_account_gcp', required: true },
    { key: 'project_id', label: 'f_project', required: true },
    { key: 'dataset_id', label: 'f_dataset', required: true },
    { key: 'table_id', label: 'f_table', required: true },
    { key: 'job_project_id', label: 'f_job_project', required: true },
    { key: 'location', label: 'f_location', required: true },
    { key: 'wif_provider', label: 'f_wif_provider', required: true },
    { key: 'service_account', label: 'f_service_account' },
    { key: 'standard_export_table', label: 'f_standard_table' },
  ],
}

const azureScopes = ['billing_account', 'billing_profile', 'invoice_section', 'enrollment', 'department', 'enrollment_account', 'customer', 'subscription', 'resource_group']

function AddSourceTab({ t, onCreated }: { t: T; onCreated: () => void }) {
  const [provider, setProvider] = useState<ProviderName>('azure')
  const [id, setID] = useState('')
  const [name, setName] = useState('')
  const [draft, setDraft] = useState<Draft>({ scope_type: 'billing_profile' })
  const [reconcile, setReconcile] = useState(false)
  const [error, setError] = useState('')
  const [created, setCreated] = useState<Source | null>(null)
  const submit = (e: FormEvent) => {
    e.preventDefault()
    setError('')
    const kind = provider === 'aws' ? 'aws_cur2' : provider === 'azure' ? 'azure_focus' : 'gcp_focus'
    const input: SourceInput = { id, name, kind }
    const optional = (key: string) => (draft[key] ? { [key]: draft[key] } : {})
    if (provider === 'aws') {
      input.aws = { export_uri: draft.export_uri ?? '', role_arn: draft.role_arn ?? '', ...optional('region'), scope_type: 'payer' }
    } else if (provider === 'azure') {
      input.azure = {
        entra_tenant_id: draft.entra_tenant_id ?? '',
        client_id: draft.client_id ?? '',
        storage_account: draft.storage_account ?? '',
        container: draft.container ?? '',
        ...optional('root_path'),
        ...optional('storage_region'),
        export_name: draft.export_name ?? '',
        billing_scope: draft.billing_scope ?? '',
        scope_type: (draft.scope_type ?? 'billing_profile') as NonNullable<SourceInput['azure']>['scope_type'],
        reconcile,
      }
    } else {
      input.gcp = {
        billing_account_id: draft.billing_account_id ?? '',
        project_id: draft.project_id ?? '',
        dataset_id: draft.dataset_id ?? '',
        table_id: draft.table_id ?? '',
        job_project_id: draft.job_project_id ?? '',
        location: draft.location ?? '',
        wif_provider: draft.wif_provider ?? '',
        ...optional('service_account'),
        ...optional('standard_export_table'),
      }
    }
    createSource(input)
      .then((s) => {
        setCreated(s)
        onCreated()
      })
      .catch((err: unknown) => setError(message(err)))
  }
  return (
    <Card icon="plus" title={t('tabAddSource')} subtitle={t('addSourceHint')}>
      <form className="form-grid" onSubmit={submit}>
        <Segmented
          label={t('provider')}
          value={provider}
          onChange={(p) => setProvider(p)}
          options={(['aws', 'azure', 'gcp'] as const).map((p) => ({ value: p, label: t(providerKey(p)) }))}
        />
        <Field label={t('sourceID')}>
          <input required pattern="[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?" value={id} onChange={(e) => setID(e.target.value)} />
        </Field>
        <Field label={t('sourceName')}>
          <input maxLength={200} value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        {fieldsOf[provider].map((f) => (
          <Field key={`${provider}-${f.key}`} label={t(f.label)}>
            <input required={f.required} value={draft[f.key] ?? ''} onChange={(e) => setDraft({ ...draft, [f.key]: e.target.value })} />
          </Field>
        ))}
        {provider === 'azure' && (
          <>
            <Field label={t('f_scope_type')}>
              <select value={draft.scope_type ?? 'billing_profile'} onChange={(e) => setDraft({ ...draft, scope_type: e.target.value })}>
                {azureScopes.map((s) => (
                  <option key={s} value={s}>
                    {s}
                  </option>
                ))}
              </select>
            </Field>
            <label className="check">
              <input type="checkbox" checked={reconcile} onChange={(e) => setReconcile(e.target.checked)} /> {t('f_reconcile')}
            </label>
          </>
        )}
        <div className="form-actions wide">
          <button type="submit" className="primary">
            {t('createSource')}
          </button>
        </div>
      </form>
      {error && <Notice tone="danger" role="alert">{error}</Notice>}
      {created && (
        <Notice tone="success" role="status">
          {t('sourceCreated')}
          <Trust t={t} source={created} />
        </Notice>
      )}
    </Card>
  )
}
