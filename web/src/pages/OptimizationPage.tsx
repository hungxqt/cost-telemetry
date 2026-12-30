import { Fragment, useEffect, useState } from 'react'

import {
  approvedActionsCSV,
  getCoverage,
  getOptimizationSummary,
  getOwners,
  getRemediationStatus,
  listActions,
  listFindings,
  proposeAction,
  recordOutcome,
  requestOwner,
  respondToFinding,
  setOwners,
  submitAction,
  type Action,
  type CommitmentCoverage,
  type Finding,
  type OptimizationSummary,
  type Owners,
  type RemediationStatus,
} from '../api/client'
import { Icon } from '../components/Icon'
import { Badge, Card, EmptyState, Field, Loading, MonthStepper, Notice, PageHeader, Segmented, ShareBar, Stat, StatusBadge, Switch, statusLabel, toneOf, type T } from '../components/ui'
import { formatMoney, monthOf, percentOf, roundDecimal, sumDecimals } from '../format'
import type { Locale } from '../i18n'
import { PlanPanel, RemediationSettings } from './RemediationPanels'

type Props = {
  locale: Locale
  t: T
  permissions: readonly string[]
  userID: string | undefined
}

type Metric = { metric: string; stat: string; points: number; avg: string; max: string }

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

function evidenceText(f: Finding): string {
  const ev = f.evidence as { metrics?: Metric[]; error?: string }
  if (ev.error) return ev.error
  return (ev.metrics ?? []).map((m) => `${m.metric} ${m.stat}: avg ${roundDecimal(m.avg, 1)}, max ${roundDecimal(m.max, 1)} (${m.points}d)`).join('; ')
}

export function OptimizationPage({ locale, t, permissions, userID }: Props) {
  const can = (p: string) => permissions.includes(p)
  const [summary, setSummary] = useState<OptimizationSummary | null>(null)
  const [findings, setFindings] = useState<Finding[] | null>(null)
  const [actions, setActions] = useState<Action[]>([])
  const [mine, setMine] = useState(false)
  const [notes, setNotes] = useState<Record<string, string>>({})
  const [notice, setNotice] = useState('')
  const [refresh, setRefresh] = useState(0)
  // Optimization Playbooks (ADR-0017): nothing of it shows unless the
  // deployment and the tenant both allow at least assisted remediation.
  const [remediation, setRemediation] = useState<RemediationStatus | null>(null)
  const [openPlan, setOpenPlan] = useState('')

  useEffect(() => {
    const controller = new AbortController()
    const fail = (err: unknown) => controller.signal.aborted || setNotice(message(err))
    getRemediationStatus(controller.signal)
      .then(setRemediation)
      .catch(() => undefined)
    getOptimizationSummary(controller.signal).then(setSummary).catch(fail)
    listFindings({ mine }, controller.signal)
      .then((r) => setFindings(r.findings))
      .catch(fail)
    listActions(controller.signal)
      .then((r) => setActions(r.actions))
      .catch(fail)
    return () => controller.abort()
  }, [mine, refresh])

  const act = (p: Promise<unknown>) =>
    p
      .then(() => {
        setNotice(t('done'))
        setRefresh((n) => n + 1)
      })
      .catch((err: unknown) => setNotice(message(err)))
  const note = (id: string) => notes[id] ?? ''

  const open = (summary?.lines ?? []).filter((l) => l.category === 'resource' && !['rejected', 'resolved', 'actioned'].includes(l.status))
  const commitments = (summary?.lines ?? []).filter((l) => l.category === 'commitment' && l.status !== 'resolved')
  const total = (lines: typeof open) => sumDecimals(lines.map((l) => l.monthly_savings))
  const currency = summary?.lines[0]?.currency ?? 'USD'
  const awaiting = (summary?.lines ?? []).filter((l) => l.status === 'awaiting_owner').reduce((n, l) => n + l.findings, 0)
  const openCount = open.reduce((n, l) => n + l.findings, 0)
  const playbooks = remediation !== null && (remediation.effective_mode === 'assisted' || remediation.effective_mode === 'managed')

  return (
    <section aria-labelledby="optimization-title" className="page">
      <PageHeader
        id="optimization-title"
        title={t('navOptimization')}
        subtitle={t('subOptimization')}
        actions={<Switch label={t('myFindings')} checked={mine} onChange={setMine} />}
      />
      {notice && <Notice role="status">{notice}</Notice>}
      {remediation?.kill_switch.on && (
        <Notice tone="danger" role="alert">
          {t('pbKillSwitchOn')}
        </Notice>
      )}
      <div className="grid stats">
        <Stat hero icon="optimization" label={t('savingsOpen')} value={formatMoney(total(open), currency, locale)} testId="savings-total" footer={`${openCount} ${t('findings').toLowerCase()}`} />
        <Stat icon="layers" label={t('savingsCommitments')} value={formatMoney(total(commitments), currency, locale)} />
        <Stat icon="user" label={statusLabel(t, 'awaiting_owner')} value={awaiting} />
      </div>

      <CoverageCard locale={locale} t={t} />

      {findings?.length === 0 && (
        <Card>
          <EmptyState icon="optimization" title={t('noFindings')} />
        </Card>
      )}
      {findings && findings.length > 0 && (
        <div className="feed">
          {findings.map((f) => {
            const isOwner = f.owner_user_id !== undefined && f.owner_user_id === userID
            const canAnswer = can('findings:manage') || (can('findings:respond') && isOwner)
            const showNote = canAnswer || can('actions:propose')
            const evidence = evidenceText(f)
            return (
              <article key={f.finding_id} className={`feed-item tone-${f.verification === 'contradicted' ? 'danger' : 'success'}`} aria-label={`${f.resource_type} ${f.resource_id}`}>
                <div className="feed-head">
                  <div>
                    <p className="feed-title">
                      {f.action_type}: {f.recommended_summary || f.current_summary}
                    </p>
                    <div className="feed-meta">
                      <span className="mono">
                        {f.resource_type} {f.resource_id}
                      </span>
                      <span>
                        {f.provider ? `${t(`prov_${f.provider}`)} · ` : ''}
                        {f.account_id} · {f.region}
                      </span>
                      <span>{f.origin}</span>
                    </div>
                  </div>
                  <div className="figure">
                    <span className="figure-label">{t('savingsMonthly')}</span>
                    <span className="figure-value big">{formatMoney(f.monthly_savings, f.currency, locale)}</span>
                  </div>
                </div>
                <div className="row">
                  <StatusBadge t={t} status={f.status} />
                  <Badge tone={toneOf(f.verification)}>
                    {t('evidence')}: {statusLabel(t, f.verification)}
                  </Badge>
                  <Badge>{f.classification}</Badge>
                  <span className="muted">
                    <Icon name="user" size={14} /> {f.owner_email ?? (f.owner || '—')}
                  </span>
                  {f.exception_until && <span className="muted">→ {f.exception_until}</span>}
                </div>
                {evidence && <p className="muted">{evidence}</p>}
                {(showNote || (can('findings:manage') && f.status === 'open' && f.owner_user_id)) && (
                  <div className="feed-foot">
                    {showNote && (
                      <input
                        aria-label={`${t('note')} ${f.finding_id}`}
                        placeholder={t('note')}
                        value={note(f.finding_id)}
                        onChange={(e) => setNotes({ ...notes, [f.finding_id]: e.target.value })}
                      />
                    )}
                    {can('findings:manage') && f.status === 'open' && f.owner_user_id && (
                      <button type="button" className="sm" onClick={() => void act(requestOwner(f.finding_id, note(f.finding_id)))}>
                        {t('askOwner')}
                      </button>
                    )}
                    {canAnswer && (f.status === 'open' || f.status === 'awaiting_owner') && (
                      <>
                        <button type="button" className="sm primary" onClick={() => void act(respondToFinding(f.finding_id, { decision: 'accept', note: note(f.finding_id) }))}>
                          {t('accept')}
                        </button>
                        <button type="button" className="sm danger" onClick={() => void act(respondToFinding(f.finding_id, { decision: 'reject', note: note(f.finding_id) }))}>
                          {t('reject')}
                        </button>
                      </>
                    )}
                    {can('actions:propose') && f.status === 'accepted' && (
                      <button type="button" className="sm primary" onClick={() => void act(proposeAction(f.finding_id, note(f.finding_id) || `${f.action_type} ${f.resource_id}`))}>
                        {t('proposeAction')}
                      </button>
                    )}
                  </div>
                )}
              </article>
            )
          })}
        </div>
      )}

      <Card
        icon="check"
        title={t('actions')}
        className="flush"
        actions={
          <a className="btn sm" href={approvedActionsCSV} download>
            <Icon name="download" size={16} />
            {t('exportApproved')}
          </a>
        }
      >
        {actions.length === 0 ? (
          <EmptyState icon="check" title={t('noActions')} />
        ) : (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{t('action')}</th>
                  <th className="num">{t('savingsMonthly')}</th>
                  <th>{t('status')}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {actions.map((a) => (
                  <Fragment key={a.action_id}>
                  <tr>
                    <td>
                      <span className="cell-main">
                        {a.action_type} {a.resource_id}
                      </span>
                      <span className="cell-sub">{a.summary}</span>
                    </td>
                    <td className="num">{formatMoney(a.monthly_savings, a.currency, locale)}</td>
                    <td>
                      <div className="row">
                        <StatusBadge t={t} status={a.status} />
                        <Badge tone={a.risk === 'high' ? 'danger' : a.risk === 'medium' ? 'warning' : 'neutral'}>{statusLabel(t, a.risk)}</Badge>
                        {a.change_ref && <span className="muted mono">{a.change_ref}</span>}
                      </div>
                    </td>
                    <td className="actions">
                      {playbooks && (
                        <button type="button" className="sm" aria-expanded={openPlan === a.action_id} onClick={() => setOpenPlan(openPlan === a.action_id ? '' : a.action_id)}>
                          {t('pbPlaybook')}
                        </button>
                      )}
                      {can('actions:propose') && a.status === 'proposed' && a.proposed_by === userID && (
                        <button type="button" className="sm primary" onClick={() => void act(submitAction(a.action_id))}>
                          {t('submitForApproval')}
                        </button>
                      )}
                      {can('actions:implement') && a.status === 'approved' && (
                        <button
                          type="button"
                          className="sm"
                          onClick={() => {
                            const ref = window.prompt(t('changeRef')) ?? ''
                            if (ref) void act(recordOutcome(a.action_id, { status: 'implemented', change_ref: ref }))
                          }}
                        >
                          {t('markImplemented')}
                        </button>
                      )}
                    </td>
                  </tr>
                  {playbooks && remediation && openPlan === a.action_id && (
                    <tr>
                      <td colSpan={4}>
                        <PlanPanel locale={locale} t={t} permissions={permissions} action={a} status={remediation} onChanged={() => setRefresh((n) => n + 1)} />
                      </td>
                    </tr>
                  )}
                  </Fragment>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {remediation && remediation.deployment_mode !== 'off' && (
        <RemediationSettings locale={locale} t={t} permissions={permissions} status={remediation} onChanged={() => setRefresh((n) => n + 1)} />
      )}
      {can('findings:manage') && <OwnerSettings t={t} />}
    </section>
  )
}

type CoverageResult = { month: string } & ({ kind: 'ready'; data: CommitmentCoverage } | { kind: 'error'; message: string })

const scopes = ['compute', 'database'] as const
const coverageProviders = ['aws', 'azure', 'gcp'] as const
type CoverageProvider = (typeof coverageProviders)[number]

// supportedScope says whether a provider's export can show a scope's coverage.
const supportedScope = (p: CoverageProvider, scope: (typeof scopes)[number]) => p === 'aws' || (p === 'azure' && scope === 'compute')

// CoverageCard shows how much of the usage that commitments can cover was
// covered in a month, at on-demand prices.
function CoverageCard({ locale, t }: { locale: Locale; t: T }) {
  const [month, setMonth] = useState(() => monthOf(new Date()))
  const [result, setResult] = useState<CoverageResult | null>(null)
  const [provider, setProvider] = useState<CoverageProvider>('aws')

  useEffect(() => {
    const controller = new AbortController()
    getCoverage(month, controller.signal)
      .then((data) => setResult({ month, kind: 'ready', data }))
      .catch((err: unknown) => controller.signal.aborted || setResult({ month, kind: 'error', message: message(err) }))
    return () => controller.abort()
  }, [month])

  const state = result?.month === month ? result : null
  const rows = state?.kind === 'ready' ? state.data.scopes.filter((r) => r.provider === provider) : []
  // One currency per card: the one with the most eligible usage.
  const currency = rows.reduce<{ c: string; v: number } | null>((best, r) => {
    const v = Number(roundDecimal(r.eligible_list_cost, 0))
    return best === null || v > best.v ? { c: r.currency, v } : best
  }, null)?.c

  return (
    <Card icon="shieldCheck" title={t('covTitle')} subtitle={t('covSubtitle')} actions={<MonthStepper t={t} label={t('month')} value={month} onChange={setMonth} />}>
      {state === null && <Loading label={t('loading')} />}
      {state?.kind === 'error' && (
        <Notice tone="danger" role="alert">
          {state.message}
        </Notice>
      )}
      <Segmented label={t('provider')} value={provider} onChange={setProvider} options={coverageProviders.map((p) => ({ value: p, label: t(`prov_${p}`) }))} />
      {state?.kind === 'ready' && (
        <div className="grid two">
          {scopes.map((scope) => {
            const row = rows.find((r) => r.scope === scope && r.currency === currency)
            const money = (v: string) => formatMoney(v, row?.currency ?? 'USD', locale)
            return (
              <div key={scope} className="coverage" data-testid={`coverage-${scope}`}>
                <div className="row between">
                  <div>
                    <p className="feed-title">{t(`cov_${scope}`)}</p>
                    <p className="muted">{t(`cov_${scope}Hint`)}</p>
                  </div>
                  <span className="coverage-value">{row?.coverage === undefined ? '—' : `${percentOf(row.coverage, 1)}%`}</span>
                </div>
                {row ? (
                  <>
                    <ShareBar percent={row.coverage === undefined ? 0 : Number(percentOf(row.coverage, 1))} />
                    <dl className="kv">
                      <dt>{t('covCovered')}</dt>
                      <dd>
                        {money(row.covered_list_cost)} {t('covOf')} {money(row.eligible_list_cost)}
                      </dd>
                      <dt>{t('covOnDemand')}</dt>
                      <dd>{money(row.on_demand_cost)}</dd>
                    </dl>
                  </>
                ) : (
                  <p className="muted">{supportedScope(provider, scope) ? t('covNone') : t(provider === 'gcp' ? 'covUnsupportedGcp' : 'covUnsupported')}</p>
                )}
              </div>
            )
          })}
        </div>
      )}
    </Card>
  )
}

function OwnerSettings({ t }: { t: T }) {
  const [owners, setOwnersState] = useState<Owners | null>(null)
  const [text, setText] = useState('')
  const [notice, setNotice] = useState('')

  useEffect(() => {
    const controller = new AbortController()
    getOwners(controller.signal)
      .then((o) => {
        setOwnersState(o)
        setText(o.mappings.map((m) => `${m.tag_value}=${m.email}`).join('\n'))
      })
      .catch(() => undefined)
    return () => controller.abort()
  }, [])

  if (!owners) return null
  return (
    <Card icon="user" title={t('ownerSettings')}>
      <form
        className="stack"
        onSubmit={(e) => {
          e.preventDefault()
          const mappings = text
            .split('\n')
            .map((l) => l.trim())
            .filter(Boolean)
            .map((l) => {
              const [tag_value = '', email = ''] = l.split('=')
              return { tag_value: tag_value.trim(), email: email.trim() }
            })
          setOwners({ tag_key: owners.tag_key, mappings })
            .then((o) => {
              setOwnersState(o)
              setNotice(t('done'))
            })
            .catch((err: unknown) => setNotice(message(err)))
        }}
      >
        {notice && <Notice role="status">{notice}</Notice>}
        <Field label={t('ownerTagKey')}>
          <input value={owners.tag_key} onChange={(e) => setOwnersState({ ...owners, tag_key: e.target.value })} />
        </Field>
        <Field label={t('ownerMappings')}>
          <textarea rows={4} value={text} onChange={(e) => setText(e.target.value)} placeholder="<tag-value>=<user e-mail>" />
        </Field>
        <div className="form-actions">
          <button type="submit" className="primary">
            {t('save')}
          </button>
        </div>
      </form>
    </Card>
  )
}
