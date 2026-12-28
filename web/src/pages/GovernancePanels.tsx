import { useEffect, useState, type FormEvent } from 'react'

import {
  createRateSet,
  getDataPolicy,
  listRateSets,
  setDataPolicy,
  type DataPolicyStatus,
  type ProviderName,
  type RateSet,
  type RateSetInput,
} from '../api/client'
import { Card, EmptyState, Field, Loading, Notice, StatusBadge, Switch, type T } from '../components/ui'
import { shortDateTime } from '../format'
import type { Locale, MessageKey } from '../i18n'

const message = (err: unknown) => (err instanceof Error ? err.message : String(err))
const allProviders: ProviderName[] = ['aws', 'azure', 'gcp']
const list = (s: string) =>
  s
    .split(',')
    .map((v) => v.trim())
    .filter((v) => v !== '')

// PolicyTab shows the tenant's data policy; administrators change it. Azure
// and Google Cloud data are copied only once the policy allows them.
export function PolicyTab({ locale, t, canManage }: { locale: Locale; t: T; canManage: boolean }) {
  const [status, setStatus] = useState<DataPolicyStatus | null>(null)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [round, setRound] = useState(0)
  const [providers, setProviders] = useState<ProviderName[]>([])
  const [locations, setLocations] = useState('')
  const [regions, setRegions] = useState('')
  const [rawDays, setRawDays] = useState(400)
  const [aggMonths, setAggMonths] = useState(37)
  const [ai, setAI] = useState(true)
  const [reason, setReason] = useState('')

  useEffect(() => {
    const controller = new AbortController()
    getDataPolicy(controller.signal)
      .then((s) => {
        setStatus(s)
        const p = s.policy
        setProviders(p.allowed_providers)
        setLocations(p.source_locations.join(', '))
        setRegions(p.processing_regions.join(', '))
        setRawDays(p.raw_retention_days)
        setAggMonths(p.aggregate_retention_months)
        setAI(p.ai_processing)
      })
      .catch((err: unknown) => controller.signal.aborted || setError(message(err)))
    return () => controller.abort()
  }, [round])

  if (error) return <Notice tone="danger" role="alert">{error}</Notice>
  if (!status) return <Loading label={t('loading')} />
  const p = status.policy
  const r = status.last_retention
  const submit = (e: FormEvent) => {
    e.preventDefault()
    setNotice('')
    setDataPolicy({
      allowed_providers: providers,
      source_locations: list(locations),
      processing_regions: list(regions),
      raw_retention_days: rawDays,
      aggregate_retention_months: aggMonths,
      ai_processing: ai,
      expected_version: p.version,
      reason,
    })
      .then(() => {
        setReason('')
        setNotice(t('policySaved'))
        setRound((n) => n + 1)
      })
      .catch((err: unknown) => setNotice(message(err)))
  }
  const toggle = (name: ProviderName, on: boolean) => setProviders((cur) => (on ? [...cur.filter((x) => x !== name), name] : cur.filter((x) => x !== name)))
  return (
    <>
      <Notice>{t('policyHint')}</Notice>
      {notice && <Notice role="status">{notice}</Notice>}
      <div className="grid side">
        <Card icon="shieldCheck" title={t('tabPolicy')} subtitle={p.version === 0 ? t('policyDefaults') : `${t('version')} ${p.version}`}>
          <form className="form-grid" onSubmit={submit} data-testid="policy-form">
            <fieldset className="wide checklist" disabled={!canManage}>
              <legend className="field-label">{t('policyAllowedProviders')}</legend>
              {allProviders.map((name) => (
                <label key={name}>
                  <input type="checkbox" checked={providers.includes(name)} onChange={(e) => toggle(name, e.target.checked)} />
                  {t(`prov_${name}` as MessageKey)}
                </label>
              ))}
            </fieldset>
            <Field label={t('policySourceLocations')} hint={t('policyListHint')}>
              <input value={locations} disabled={!canManage} onChange={(e) => setLocations(e.target.value)} placeholder="eu, westeurope" />
            </Field>
            <Field label={t('policyProcessingRegions')}>
              <input value={regions} disabled={!canManage} onChange={(e) => setRegions(e.target.value)} placeholder="eu-west-1" />
            </Field>
            <Field label={t('policyRawDays')}>
              <input type="number" min={30} max={3650} value={rawDays} disabled={!canManage} onChange={(e) => setRawDays(Number(e.target.value))} />
            </Field>
            <Field label={t('policyAggMonths')}>
              <input type="number" min={13} max={120} value={aggMonths} disabled={!canManage} onChange={(e) => setAggMonths(Number(e.target.value))} />
            </Field>
            <div className="wide">
              <Switch label={t('policyAI')} checked={ai} onChange={setAI} disabled={!canManage} />
            </div>
            {canManage && (
              <>
                <Field label={t('policyReason')} grow>
                  <input required minLength={3} maxLength={1000} value={reason} onChange={(e) => setReason(e.target.value)} />
                </Field>
                <div className="form-actions wide">
                  <button type="submit" className="primary">
                    {t('save')}
                  </button>
                </div>
              </>
            )}
          </form>
        </Card>
        <Card icon="clock" title={t('policyLastRetention')}>
          <dl className="kv">
            <dt>{t('policyRegion')}</dt>
            <dd className="mono">{status.processing_region || '-'}</dd>
            {p.updated_at && (
              <>
                <dt>{t('version')}</dt>
                <dd>
                  {p.version} · {shortDateTime(p.updated_at, locale)}
                </dd>
                <dt>{t('reason')}</dt>
                <dd>{p.reason}</dd>
              </>
            )}
          </dl>
          {r ? (
            <dl className="kv" data-testid="retention">
              <dt>{t('status')}</dt>
              <dd>
                <StatusBadge t={t} status={r.status} /> {shortDateTime(r.finished_at, locale)}
              </dd>
              <dt>{t('policyRetentionResult')}</dt>
              <dd>
                {r.raw_objects_deleted} {t('policyRawObjects')} · {r.gold_files_removed} {t('policyGoldFiles')} · {r.mart_rows_deleted} {t('policyMartRows')}
              </dd>
            </dl>
          ) : (
            <p className="muted">-</p>
          )}
        </Card>
      </div>
    </>
  )
}

// parseRates reads "FROM TO RATE" lines; rates stay decimal strings.
export function parseRates(text: string): RateSetInput['rates'] | null {
  const out: RateSetInput['rates'] = []
  for (const line of text.split('\n')) {
    const parts = line.trim().split(/\s+/)
    if (parts.length === 1 && parts[0] === '') continue
    const [from, to, rate] = parts
    if (parts.length !== 3 || !from || !to || !rate || !/^[A-Za-z]{3}$/.test(from) || !/^[A-Za-z]{3}$/.test(to) || !/^\d+(\.\d+)?$/.test(rate)) return null
    out.push({ from_currency: from.toUpperCase(), to_currency: to.toUpperCase(), rate })
  }
  return out.length > 0 ? out : null
}

// RatesTab lists the tenant's immutable rate sets; analysts add new ones.
export function RatesTab({ locale, t, canManage }: { locale: Locale; t: T; canManage: boolean }) {
  const [sets, setSets] = useState<RateSet[] | null>(null)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [round, setRound] = useState(0)
  const [name, setName] = useState('')
  const [date, setDate] = useState('')
  const [source, setSource] = useState('')
  const [lines, setLines] = useState('')

  useEffect(() => {
    const controller = new AbortController()
    listRateSets(controller.signal)
      .then((l) => setSets(l.rate_sets))
      .catch((err: unknown) => controller.signal.aborted || setError(message(err)))
    return () => controller.abort()
  }, [round])

  if (error) return <Notice tone="danger" role="alert">{error}</Notice>
  if (!sets) return <Loading label={t('loading')} />
  const submit = (e: FormEvent) => {
    e.preventDefault()
    const rates = parseRates(lines)
    if (!rates) {
      setNotice(t('rateLineInvalid'))
      return
    }
    createRateSet({ name, effective_date: date, source, rates })
      .then(() => {
        setNotice(t('rateSetCreated'))
        setLines('')
        setRound((n) => n + 1)
      })
      .catch((err: unknown) => setNotice(message(err)))
  }
  return (
    <>
      <Notice>{t('ratesImmutable')}</Notice>
      {notice && <Notice role="status">{notice}</Notice>}
      <Card icon="chargeback" title={t('tabRates')}>
        {sets.length === 0 ? (
          <EmptyState icon="chargeback" title={t('noRateSets')} />
        ) : (
          <div className="table-wrap">
            <table className="compact">
              <thead>
                <tr>
                  <th>{t('rateSetName')}</th>
                  <th>{t('effectiveDate')}</th>
                  <th>{t('version')}</th>
                  <th>{t('rateSource')}</th>
                  <th>{t('lastRun')}</th>
                </tr>
              </thead>
              <tbody>
                {sets.map((s) => (
                  <tr key={s.rate_set_id}>
                    <td className="mono">{s.name}</td>
                    <td>{s.effective_date}</td>
                    <td>{s.version}</td>
                    <td>{s.source}</td>
                    <td>{shortDateTime(s.created_at, locale)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {canManage && (
        <Card icon="plus" title={t('createRateSet')}>
          <form className="form-grid" onSubmit={submit}>
            <Field label={t('rateSetName')}>
              <input required pattern="[a-z0-9][a-z0-9_.\-]{0,63}" value={name} onChange={(e) => setName(e.target.value)} placeholder="treasury-month-end" />
            </Field>
            <Field label={t('effectiveDate')}>
              <input required type="date" value={date} onChange={(e) => setDate(e.target.value)} />
            </Field>
            <Field label={t('rateSource')} grow>
              <input required minLength={2} maxLength={200} value={source} onChange={(e) => setSource(e.target.value)} />
            </Field>
            <div className="wide">
              <Field label={t('rateLines')}>
                <textarea required rows={4} value={lines} onChange={(e) => setLines(e.target.value)} />
              </Field>
            </div>
            <div className="form-actions wide">
              <button type="submit" className="primary">
                {t('createRateSet')}
              </button>
            </div>
          </form>
        </Card>
      )}
    </>
  )
}
