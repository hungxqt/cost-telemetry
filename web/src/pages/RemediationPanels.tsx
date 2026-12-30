import { useEffect, useState, type ReactNode } from 'react'

import {
  ApiError,
  cancelExecution,
  createActionPlan,
  createRemediationConnection,
  getActionPlan,
  getExecutionPolicy,
  getPlaybookMappings,
  listExecutions,
  listPlaybooks,
  listRemediationConnections,
  planExportURL,
  registerPlaybook,
  requestExecution,
  resolveExecution,
  retirePlaybook,
  setExecutionPolicy,
  setKillSwitch,
  setPlaybookMappings,
  updateRemediationConnection,
  type Action,
  type Execution,
  type ExecutionPolicyView,
  type LocalizedText,
  type Plan,
  type PlanView,
  type PlaybookInfo,
  type PlaybookOption,
  type PlaybookStep,
  type RemediationConnection,
  type RemediationStatus,
} from '../api/client'
import { Icon } from '../components/Icon'
import { Badge, Card, Field, Loading, Notice, StatusBadge, statusLabel, type T, type Tone } from '../components/ui'
import { formatMoney, shortDateTime } from '../format'
import { isMessageKey, type Locale } from '../i18n'

function text(locale: Locale, v: LocalizedText | undefined): string {
  if (!v) return ''
  return (locale === 'vi' ? v.vi || v.en : v.en || v.vi) ?? ''
}

// label translates a code with a prefix when the catalogue knows it.
function label(t: T, prefix: string, code: string): string {
  const key = `${prefix}${code}`
  return isMessageKey(key) ? t(key) : code.replaceAll('_', ' ')
}

// reasonText turns a refusal into a sentence: the stable reason code when
// the catalogue knows it, with the server's detail.
function reasonText(t: T, reason: string | undefined, detail: string | undefined): string {
  const known = reason ? label(t, 'deny_', reason) : ''
  return [known, detail].filter(Boolean).join(' ')
}

function failure(t: T, err: unknown): string {
  if (err instanceof ApiError && err.reason) return reasonText(t, err.reason, err.message)
  return err instanceof Error ? err.message : String(err)
}

const riskTone = (risk: string): Tone => (risk === 'high' ? 'danger' : risk === 'medium' ? 'warning' : 'neutral')
const checkTone = (c: { level: string; status: string }): Tone =>
  c.status === 'pass' ? 'success' : c.level === 'block' && c.status === 'fail' ? 'danger' : 'warning'

function Steps({ title, steps, locale }: { title: string; steps: PlaybookStep[]; locale: Locale }) {
  if (steps.length === 0) return null
  return (
    <div>
      <h4>{title}</h4>
      <ol className="stack">
        {steps.map((s, i) => (
          <li key={i}>
            {text(locale, s.text)}
            {s.command && <pre className="mono">{s.command}</pre>}
          </li>
        ))}
      </ol>
    </div>
  )
}

type PanelProps = {
  locale: Locale
  t: T
  permissions: readonly string[]
  action: Action
  status: RemediationStatus
  onChanged: () => void
}

// PlanPanel shows the playbook plan of an action: what would change, the
// checks, the cost, the steps and the executions. In managed mode it also
// offers to run the customer's automation, and says why it cannot.
export function PlanPanel({ locale, t, permissions, action, status, onChanged }: PanelProps) {
  const can = (p: string) => permissions.includes(p)
  const [view, setView] = useState<PlanView | null>(null)
  const [executions, setExecutions] = useState<Execution[]>([])
  const [notice, setNotice] = useState('')
  const [refresh, setRefresh] = useState(0)
  const [changeRef, setChangeRef] = useState('')
  const [form, setForm] = useState(false)

  useEffect(() => {
    const controller = new AbortController()
    const fail = (err: unknown) => controller.signal.aborted || setNotice(failure(t, err))
    getActionPlan(action.action_id, controller.signal).then(setView).catch(fail)
    listExecutions(action.action_id, controller.signal)
      .then((r) => setExecutions(r.executions))
      .catch(fail)
    return () => controller.abort()
  }, [action.action_id, refresh, t])

  const reload = () => setRefresh((n) => n + 1)
  const act = (p: Promise<unknown>) =>
    p
      .then(() => {
        setNotice(t('done'))
        reload()
        onChanged()
      })
      .catch((err: unknown) => setNotice(failure(t, err)))

  if (!view) return <Loading label={t('loading')} />
  const plan = view.plan ?? null
  const canPlan = can('actions:propose') && (view.action_status === 'proposed' || view.action_status === 'approved')
  const managed = view.mode === 'managed' && plan?.managed === true && can('actions:execute')

  return (
    <div className="stack" data-testid={`plan-${action.action_id}`}>
      {notice && <Notice role="status">{notice}</Notice>}
      {!plan && view.playbooks.length === 0 && <p className="muted">{t('pbNoPlaybook')}</p>}
      {plan && <PlanDetails locale={locale} t={t} plan={plan} view={view} actionID={action.action_id} onReload={reload} />}
      {managed && plan && (
        <div className="stack">
          <p className="muted">{t('pbRunHint')}</p>
          <div className="row">
            <input aria-label={t('pbChangeRef')} placeholder={t('pbChangeRef')} value={changeRef} onChange={(e) => setChangeRef(e.target.value)} />
            {view.apply && (
              <button type="button" className="sm primary" disabled={!view.apply.allowed} onClick={() => void act(requestExecution(action.action_id, 'apply', changeRef))}>
                <Icon name="play" size={16} />
                {t('pbRun')}
              </button>
            )}
            {view.rollback && (
              <button type="button" className="sm danger" disabled={!view.rollback.allowed} onClick={() => void act(requestExecution(action.action_id, 'rollback', changeRef))}>
                {t('pbRollback')}
              </button>
            )}
          </div>
          {view.apply && !view.apply.allowed && view.action_status === 'approved' && (
            <p className="muted">
              {t('pbDenied')}: {reasonText(t, view.apply.reason, view.apply.detail)}
            </p>
          )}
          {view.rollback && !view.rollback.allowed && view.action_status === 'implemented' && (
            <p className="muted">
              {t('pbDenied')}: {reasonText(t, view.rollback.reason, view.rollback.detail)}
            </p>
          )}
        </div>
      )}
      {canPlan && view.playbooks.length > 0 && (plan && !form ? (
        <button type="button" className="sm" onClick={() => setForm(true)}>
          {t('pbNewPlan')}
        </button>
      ) : (
        <PlanForm locale={locale} t={t} options={view.playbooks} replaces={plan !== null} onSubmit={(input) => act(createActionPlan(action.action_id, input)).then(() => setForm(false))} />
      ))}
      <ExecutionList locale={locale} t={t} executions={executions} canExecute={can('actions:execute')} act={act} />
      {status.kill_switch.on && <Notice tone="danger">{t('pbKillSwitchOn')}</Notice>}
    </div>
  )
}

function PlanDetails({ locale, t, plan, view, actionID, onReload }: { locale: Locale; t: T; plan: Plan; view: PlanView; actionID: string; onReload: () => void }) {
  const r = plan.rendered
  const attrs = [...new Set([...Object.keys(plan.change.before), ...Object.keys(plan.change.after)])].sort()
  return (
    <div className="stack">
      <div className="row">
        <span className="cell-main">{text(locale, r.title) || plan.playbook_id}</span>
        <span className="muted mono">
          {plan.playbook_id}@{plan.playbook_version}
        </span>
        <StatusBadge t={t} status={plan.status} />
        <Badge tone={riskTone(plan.risk)}>{statusLabel(t, plan.risk)}</Badge>
        <Badge tone={plan.reversibility === 'irreversible' ? 'danger' : 'neutral'}>
          {label(t, 'pbRev_', plan.reversibility)}
          {plan.reversibility === 'automatic' && !r.rollback_immediate ? `, ${t('pbRollbackDelayed')}` : ''}
        </Badge>
        <Badge>{label(t, 'pbDowntime_', r.downtime)}</Badge>
        <Badge>{label(t, 'pbDryRun_', r.dry_run)}</Badge>
        {!plan.managed && <Badge>{t('pbAssistedOnly')}</Badge>}
        {plan.iac_managed && (
          <Badge tone="warning">
            {t('pbIacManaged')}: {plan.iac_managed}
          </Badge>
        )}
      </div>
      <p className="muted">{text(locale, r.summary)}</p>
      {plan.status === 'inspecting' && (
        <div className="row">
          <span className="muted">{t('pbInspecting')}</span>
          <button type="button" className="sm" onClick={onReload}>
            <Icon name="refresh" size={16} />
            {t('pbReload')}
          </button>
        </div>
      )}
      {plan.error && <Notice tone="danger">{plan.error}</Notice>}
      {plan.plan_hash && (
        <>
          <dl className="kv">
            <dt>{t('pbTarget')}</dt>
            <dd className="mono">
              {plan.resource_type} {plan.resource_id} · {plan.account_id} · {plan.region}
              {plan.resource_state ? ` · ${plan.resource_state}` : ''}
            </dd>
            <dt>{t('pbPlanHash')}</dt>
            <dd className="mono">{plan.plan_hash}</dd>
            <dt>{t('pbApprovalValid')}</dt>
            <dd>{view.approval.valid && view.approval.until ? shortDateTime(view.approval.until, locale) : t('pbApprovalNone')}</dd>
          </dl>
          {attrs.length > 0 && (
            <div className="table-wrap">
              <table>
                <thead>
                  <tr>
                    <th>{t('pbAttribute')}</th>
                    <th>{t('pbBefore')}</th>
                    <th>{t('pbAfter')}</th>
                  </tr>
                </thead>
                <tbody>
                  {attrs.map((a) => (
                    <tr key={a}>
                      <td className="mono">{a}</td>
                      <td>{plan.change.before[a] ?? '—'}</td>
                      <td>{plan.change.after[a] ?? '='}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          <h4>{t('pbChecks')}</h4>
          <ul className="stack">
            {plan.checks.map((c, i) => (
              <li key={i} className="row">
                <Badge tone={checkTone(c)}>
                  {statusLabel(t, c.level)}: {statusLabel(t, c.status)}
                </Badge>
                <span>{text(locale, c.message)}</span>
              </li>
            ))}
          </ul>
          {r.parameters.length > 0 && (
            <>
              <h4>{t('pbParameters')}</h4>
              <dl className="kv">
                {r.parameters.map((p) => (
                  <Pair key={p.name} term={text(locale, p.title) || p.name}>
                    <span className="mono">{p.value}</span>
                  </Pair>
                ))}
              </dl>
            </>
          )}
          {r.attestations.length > 0 && (
            <>
              <h4>{t('pbAttestations')}</h4>
              <ul>
                {r.attestations.map((a) => (
                  <li key={a.id}>{text(locale, a.text)}</li>
                ))}
              </ul>
            </>
          )}
          <h4>{t('pbSavings')}</h4>
          <ul>
            <li>{plan.savings.no_savings ? t('pbNoSavings') : `${t('pbEstimated')}: ${formatMoney(plan.savings.estimated_monthly, plan.savings.currency || 'USD', locale)}`}</li>
            {plan.savings.incurred.map((c) => (
              <li key={c.component}>
                {t('pbIncurred')}: <span className="mono">{c.component}</span> {c.quantity} {c.unit}. {text(locale, c.note)}
              </li>
            ))}
            {plan.savings.notes.map((n, i) => (
              <li key={i}>{text(locale, n)}</li>
            ))}
          </ul>
          <Steps title={t('pbSteps')} steps={r.steps} locale={locale} />
          <Steps title={t('pbRollbackSteps')} steps={r.rollback_steps} locale={locale} />
          <Steps title={t('pbVerifySteps')} steps={r.verify_steps} locale={locale} />
          {r.notes.length > 0 && (
            <ul className="muted">
              {r.notes.map((n, i) => (
                <li key={i}>{text(locale, n)}</li>
              ))}
            </ul>
          )}
          <a className="btn sm" href={planExportURL(actionID, locale)} download>
            <Icon name="download" size={16} />
            {t('pbHandoff')}
          </a>
        </>
      )}
    </div>
  )
}

function Pair({ term, children }: { term: string; children: ReactNode }) {
  return (
    <>
      <dt>{term}</dt>
      <dd>{children}</dd>
    </>
  )
}

function PlanForm({
  locale,
  t,
  options,
  replaces,
  onSubmit,
}: {
  locale: Locale
  t: T
  options: PlaybookOption[]
  replaces: boolean
  onSubmit: (input: { playbook_id: string; parameters: Record<string, string>; attestations: string[] }) => Promise<void>
}) {
  const [id, setID] = useState(() => (options.find((o) => o.default) ?? options[0])?.playbook_id ?? '')
  const [params, setParams] = useState<Record<string, string>>({})
  const [confirmed, setConfirmed] = useState<string[]>([])
  const option = options.find((o) => o.playbook_id === id)
  if (!option) return null
  const complete = option.attestations.every((a) => confirmed.includes(a.id))
  return (
    <form
      className="stack"
      onSubmit={(e) => {
        e.preventDefault()
        const given = Object.fromEntries(Object.entries(params).filter(([name, v]) => v !== '' && option.parameters.some((p) => p.name === name)))
        void onSubmit({ playbook_id: id, parameters: given, attestations: confirmed.filter((c) => option.attestations.some((a) => a.id === c)) })
      }}
    >
      {replaces && <p className="muted">{t('pbNewPlanWarn')}</p>}
      <Field label={t('pbPlaybook')}>
        <select
          value={id}
          onChange={(e) => {
            setID(e.target.value)
            setParams({})
            setConfirmed([])
          }}
        >
          {options.map((o) => (
            <option key={o.playbook_id} value={o.playbook_id}>
              {text(locale, o.title)} ({statusLabel(t, o.risk)}
              {o.managed ? '' : `, ${t('pbAssistedOnly')}`})
            </option>
          ))}
        </select>
      </Field>
      <p className="muted">{text(locale, option.summary)}</p>
      {option.parameters.map((p) => (
        <Field key={p.name} label={`${text(locale, p.title) || p.name}${p.required && p.source === 'input' && !p.default ? ' *' : ''}`}>
          {p.type === 'enum' ? (
            <select value={params[p.name] ?? p.default ?? ''} onChange={(e) => setParams({ ...params, [p.name]: e.target.value })}>
              {(p.allowed ?? []).map((v) => (
                <option key={v} value={v}>
                  {v}
                </option>
              ))}
            </select>
          ) : (
            <input
              inputMode={p.type === 'integer' ? 'numeric' : undefined}
              placeholder={p.source === 'input' ? (p.default ?? '') : '(auto)'}
              value={params[p.name] ?? ''}
              onChange={(e) => setParams({ ...params, [p.name]: e.target.value })}
            />
          )}
        </Field>
      ))}
      {option.attestations.map((a) => (
        <label key={a.id} className="row">
          <input
            type="checkbox"
            checked={confirmed.includes(a.id)}
            onChange={(e) => setConfirmed(e.target.checked ? [...confirmed, a.id] : confirmed.filter((c) => c !== a.id))}
          />
          <span>{text(locale, a.text)}</span>
        </label>
      ))}
      <div className="form-actions">
        <button type="submit" className="primary sm" disabled={!complete}>
          {t('pbCreatePlan')}
        </button>
      </div>
    </form>
  )
}

function ExecutionList({
  locale,
  t,
  executions,
  canExecute,
  act,
}: {
  locale: Locale
  t: T
  executions: Execution[]
  canExecute: boolean
  act: (p: Promise<unknown>) => Promise<void>
}) {
  const active = ['pending', 'prechecking', 'starting', 'running']
  if (executions.length === 0) return null
  return (
    <div>
      <h4>{t('pbExecutions')}</h4>
      <ul className="stack">
        {executions.map((x) => (
          <li key={x.execution_id} className="row" data-testid={`execution-${x.execution_id}`}>
            <Badge>{x.kind}</Badge>
            <Badge>{label(t, 'pbMode_', x.mode)}</Badge>
            <StatusBadge t={t} status={x.status} />
            {x.status === 'succeeded' && (
              <Badge tone={x.verification === 'passed' ? 'success' : x.verification === 'failed' ? 'danger' : 'warning'}>
                {t('pbVerification')}: {statusLabel(t, x.verification)}
              </Badge>
            )}
            <span className="muted">{shortDateTime(x.requested_at, locale)}</span>
            {x.change_ref && <span className="muted mono">{x.change_ref}</span>}
            {x.external_id && <span className="muted mono">{x.external_id}</span>}
            {x.reason_code && <span className="muted">{reasonText(t, x.reason_code, x.status_reason)}</span>}
            {canExecute && x.mode === 'managed' && active.includes(x.status) && !x.cancel_requested && (
              <button type="button" className="sm" onClick={() => void act(cancelExecution(x.execution_id, ''))}>
                {t('pbCancelExecution')}
              </button>
            )}
            {canExecute && x.status === 'unknown' && (
              <>
                <button
                  type="button"
                  className="sm"
                  onClick={() => {
                    const note = window.prompt(t('pbResolveNote')) ?? ''
                    if (note) void act(resolveExecution(x.execution_id, 'succeeded', note))
                  }}
                >
                  {t('pbResolve')}: {t('pbResolvedOk')}
                </button>
                <button
                  type="button"
                  className="sm"
                  onClick={() => {
                    const note = window.prompt(t('pbResolveNote')) ?? ''
                    if (note) void act(resolveExecution(x.execution_id, 'failed', note))
                  }}
                >
                  {t('pbResolve')}: {t('pbResolvedFailed')}
                </button>
              </>
            )}
          </li>
        ))}
      </ul>
    </div>
  )
}

function parse<V>(raw: string): V | null {
  try {
    return JSON.parse(raw) as V
  } catch {
    return null
  }
}

// RemediationSettings shows the modes, the execution policy, the kill
// switch, the connections and the tenant's playbooks. What a person may
// change follows their permissions; everyone who reads findings sees the
// modes and the policy.
export function RemediationSettings({ locale, t, permissions, status, onChanged }: { locale: Locale; t: T; permissions: readonly string[]; status: RemediationStatus; onChanged: () => void }) {
  const can = (p: string) => permissions.includes(p)
  const manage = can('remediation:manage')
  const [policy, setPolicy] = useState<ExecutionPolicyView | null>(null)
  const [policyText, setPolicyText] = useState('')
  const [reason, setReason] = useState('')
  const [connections, setConnections] = useState<RemediationConnection[]>([])
  const [created, setCreated] = useState<RemediationConnection | null>(null)
  const [conn, setConn] = useState({ provider: 'aws', account_id: '', source_id: '', regions: '', config: '{}' })
  const [playbooks, setPlaybooks] = useState<PlaybookInfo[]>([])
  const [definition, setDefinition] = useState('')
  const [mappings, setMappings] = useState('')
  const [notice, setNotice] = useState('')
  const [refresh, setRefresh] = useState(0)

  useEffect(() => {
    const controller = new AbortController()
    const fail = (err: unknown) => controller.signal.aborted || setNotice(failure(t, err))
    getExecutionPolicy(controller.signal)
      .then((v) => {
        setPolicy(v)
        setPolicyText(JSON.stringify((v.pending ?? v.active).policy, null, 2))
      })
      .catch(fail)
    listPlaybooks(controller.signal)
      .then((r) => setPlaybooks(r.playbooks.filter((p) => p.origin === 'custom')))
      .catch(fail)
    getPlaybookMappings(controller.signal)
      .then((m) => setMappings(JSON.stringify(m.mappings, null, 2)))
      .catch(fail)
    if (manage) {
      listRemediationConnections(controller.signal)
        .then((r) => setConnections(r.connections))
        .catch(fail)
    }
    return () => controller.abort()
  }, [manage, refresh, t])

  const act = (p: Promise<unknown>) =>
    p
      .then(() => {
        setNotice(t('done'))
        setRefresh((n) => n + 1)
        onChanged()
      })
      .catch((err: unknown) => setNotice(failure(t, err)))
  const json = <V,>(raw: string, then: (v: V) => Promise<unknown>) => {
    const v = parse<V>(raw)
    if (v === null) setNotice(t('pbInvalidJson'))
    else void act(then(v))
  }

  return (
    <Card icon="shieldCheck" title={t('pbSettings')} subtitle={t('pbSettingsHint')}>
      <div className="stack">
        {notice && <Notice role="status">{notice}</Notice>}
        <dl className="kv">
          <dt>{t('pbDeployment')}</dt>
          <dd>{label(t, 'pbRm_', status.deployment_mode)}</dd>
          <dt>{t('pbTenant')}</dt>
          <dd>
            {label(t, 'pbRm_', status.tenant_mode)} ({t('pbPolicyVersion')} {status.policy_version})
          </dd>
          <dt>{t('pbEffective')}</dt>
          <dd data-testid="remediation-mode">{label(t, 'pbRm_', status.effective_mode)}</dd>
        </dl>

        {status.kill_switch.on && (
          <Notice tone="danger" role="alert">
            {t('pbKillSwitchOn')} {status.kill_switch.reason}
          </Notice>
        )}
        {(can('remediation:stop') || manage) && (
          <div className="row">
            <input aria-label={`${t('pbKillSwitch')} ${t('reason')}`} placeholder={t('reason')} value={reason} onChange={(e) => setReason(e.target.value)} />
            {!status.kill_switch.on && can('remediation:stop') && (
              <button type="button" className="sm danger" onClick={() => void act(setKillSwitch(true, reason))}>
                {t('pbKillOn')}
              </button>
            )}
            {status.kill_switch.on && manage && (
              <button type="button" className="sm" onClick={() => void act(setKillSwitch(false, reason))}>
                {t('pbKillOff')}
              </button>
            )}
          </div>
        )}

        {policy?.pending && <Notice tone="warning">{t('pbPolicyPending')}</Notice>}
        <Field label={t('pbPolicy')}>
          <textarea rows={12} className="mono" value={policyText} readOnly={!manage} onChange={(e) => setPolicyText(e.target.value)} />
        </Field>
        {manage && (
          <div className="form-actions">
            <button type="button" className="primary sm" disabled={policy?.pending !== undefined} onClick={() => json(policyText, (p) => setExecutionPolicy(p as never, reason))}>
              {t('pbSavePolicy')}
            </button>
          </div>
        )}

        {manage && status.deployment_mode === 'managed' && (
          <>
            <h4>{t('pbConnections')}</h4>
            {created?.external_id && (
              <Notice tone="warning" role="alert">
                {t('pbExternalIdOnce')}: <span className="mono">{created.external_id}</span>
              </Notice>
            )}
            <ul className="stack">
              {connections.map((c) => (
                <li key={c.connection_id} className="row">
                  <Badge>{c.provider}</Badge>
                  <span className="mono">{c.account_id}</span>
                  <span className="muted">{c.mechanism}</span>
                  <span className="muted mono">{JSON.stringify(c.config)}</span>
                  <StatusBadge t={t} status={c.enabled ? 'active' : 'disabled'} />
                  <button type="button" className="sm" onClick={() => void act(updateRemediationConnection(c.connection_id, { enabled: !c.enabled }))}>
                    {c.enabled ? t('pbDisable') : t('pbEnable')}
                  </button>
                </li>
              ))}
            </ul>
            <form
              className="stack"
              onSubmit={(e) => {
                e.preventDefault()
                const config = parse<Record<string, string>>(conn.config)
                if (config === null) {
                  setNotice(t('pbInvalidJson'))
                  return
                }
                const regions = conn.regions
                  .split(',')
                  .map((r) => r.trim())
                  .filter(Boolean)
                createRemediationConnection({ provider: conn.provider as 'aws', account_id: conn.account_id.trim(), source_id: conn.source_id.trim(), regions, config })
                  .then((c) => {
                    setCreated(c)
                    setRefresh((n) => n + 1)
                  })
                  .catch((err: unknown) => setNotice(failure(t, err)))
              }}
            >
              <div className="row">
                <Field label={t('provider')}>
                  <select value={conn.provider} onChange={(e) => setConn({ ...conn, provider: e.target.value })}>
                    <option value="aws">AWS</option>
                    <option value="azure">Azure</option>
                    <option value="gcp">Google Cloud</option>
                  </select>
                </Field>
                <Field label={t('pbAccount')}>
                  <input value={conn.account_id} onChange={(e) => setConn({ ...conn, account_id: e.target.value })} />
                </Field>
                <Field label={t('pbSource')}>
                  <input value={conn.source_id} onChange={(e) => setConn({ ...conn, source_id: e.target.value })} />
                </Field>
              </div>
              <Field label={t('pbRegions')}>
                <input value={conn.regions} onChange={(e) => setConn({ ...conn, regions: e.target.value })} />
              </Field>
              <Field label={t('pbConfig')}>
                <textarea rows={3} className="mono" value={conn.config} onChange={(e) => setConn({ ...conn, config: e.target.value })} />
              </Field>
              <div className="form-actions">
                <button type="submit" className="sm">
                  {t('pbAddConnection')}
                </button>
              </div>
            </form>
          </>
        )}

        {(manage || playbooks.length > 0) && <h4>{t('pbCustomPlaybooks')}</h4>}
        <ul className="stack">
          {playbooks.map((p) => (
            <li key={p.id} className="row">
              <span className="mono">
                {p.id}@{p.version}
              </span>
              <span>{text(locale, p.title)}</span>
              <Badge tone={riskTone(p.risk)}>{statusLabel(t, p.risk)}</Badge>
              <StatusBadge t={t} status={p.status === 'retired' ? 'disabled' : 'active'} />
              {manage && p.status === 'active' && (
                <button type="button" className="sm" onClick={() => void act(retirePlaybook(p.id))}>
                  {t('pbRetire')}
                </button>
              )}
            </li>
          ))}
        </ul>
        {manage && (
          <>
            <Field label={t('pbDefinition')}>
              <textarea rows={6} className="mono" value={definition} onChange={(e) => setDefinition(e.target.value)} />
            </Field>
            <div className="form-actions">
              <button type="button" className="sm" disabled={definition.trim() === ''} onClick={() => json(definition, (d) => registerPlaybook(d))}>
                {t('pbRegister')}
              </button>
            </div>
            <Field label={t('pbMappings')}>
              <textarea rows={4} className="mono" value={mappings} onChange={(e) => setMappings(e.target.value)} />
            </Field>
            <div className="form-actions">
              <button type="button" className="sm" onClick={() => json(mappings, (m) => setPlaybookMappings({ mappings: m as never }))}>
                {t('pbSaveMappings')}
              </button>
            </div>
          </>
        )}
      </div>
    </Card>
  )
}
