import { useEffect, useState } from 'react'

import {
  approvedActionsCSV,
  getOptimizationSummary,
  getOwners,
  listActions,
  listFindings,
  proposeAction,
  recordOutcome,
  requestOwner,
  respondToFinding,
  setOwners,
  submitAction,
  type Action,
  type Finding,
  type OptimizationSummary,
  type Owners,
} from '../api/client'
import { formatMoney, roundDecimal } from '../format'
import type { Locale, MessageKey } from '../i18n'
import { sumDecimals } from './ExplorerPage'

type Props = {
  locale: Locale
  t: (key: MessageKey) => string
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

  useEffect(() => {
    const controller = new AbortController()
    const fail = (err: unknown) => controller.signal.aborted || setNotice(message(err))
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

  return (
    <section aria-labelledby="optimization-title">
      <h2 id="optimization-title">{t('navOptimization')}</h2>
      {notice && <p role="status">{notice}</p>}
      <div className="toolbar">
        <span data-testid="savings-total">
          {t('savingsOpen')}: <strong>{formatMoney(total(open), currency, locale)}</strong>
        </span>
        <span className="muted">
          {t('savingsCommitments')}: {formatMoney(total(commitments), currency, locale)}
        </span>
        <label>
          <input type="checkbox" checked={mine} onChange={(e) => setMine(e.target.checked)} /> {t('myFindings')}
        </label>
      </div>
      {findings?.length === 0 && <p>{t('noFindings')}</p>}
      {findings && findings.length > 0 && (
        <table>
          <thead>
            <tr>
              <th>{t('resource')}</th>
              <th>{t('recommendation')}</th>
              <th className="num">{t('savingsMonthly')}</th>
              <th>{t('evidence')}</th>
              <th>{t('owner')}</th>
              <th>{t('status')}</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {findings.map((f) => {
              const isOwner = f.owner_user_id !== undefined && f.owner_user_id === userID
              const canAnswer = can('findings:manage') || (can('findings:respond') && isOwner)
              return (
                <tr key={f.finding_id} className={f.verification === 'contradicted' ? 'alert' : undefined}>
                  <td>
                    {f.resource_type} {f.resource_id}
                    <span className="muted">
                      {' '}
                      {f.account_id} · {f.region}
                    </span>
                  </td>
                  <td>
                    {f.action_type}: {f.recommended_summary || f.current_summary}
                    <span className="muted"> ({f.origin})</span>
                  </td>
                  <td className="num">{formatMoney(f.monthly_savings, f.currency, locale)}</td>
                  <td>
                    {f.classification} · {f.verification}
                    <div className="muted">{evidenceText(f)}</div>
                  </td>
                  <td>{f.owner_email ?? (f.owner || '—')}</td>
                  <td>
                    {f.status}
                    {f.exception_until && <span className="muted"> → {f.exception_until}</span>}
                  </td>
                  <td>
                    {(canAnswer || can('actions:propose')) && (
                      <input
                        aria-label={`${t('note')} ${f.finding_id}`}
                        placeholder={t('note')}
                        value={note(f.finding_id)}
                        onChange={(e) => setNotes({ ...notes, [f.finding_id]: e.target.value })}
                      />
                    )}{' '}
                    {can('findings:manage') && f.status === 'open' && f.owner_user_id && (
                      <button type="button" onClick={() => void act(requestOwner(f.finding_id, note(f.finding_id)))}>
                        {t('askOwner')}
                      </button>
                    )}
                    {canAnswer && (f.status === 'open' || f.status === 'awaiting_owner') && (
                      <>
                        <button type="button" onClick={() => void act(respondToFinding(f.finding_id, { decision: 'accept', note: note(f.finding_id) }))}>
                          {t('accept')}
                        </button>{' '}
                        <button type="button" onClick={() => void act(respondToFinding(f.finding_id, { decision: 'reject', note: note(f.finding_id) }))}>
                          {t('reject')}
                        </button>
                      </>
                    )}
                    {can('actions:propose') && f.status === 'accepted' && (
                      <button type="button" onClick={() => void act(proposeAction(f.finding_id, note(f.finding_id) || `${f.action_type} ${f.resource_id}`))}>
                        {t('proposeAction')}
                      </button>
                    )}
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      )}

      <h3>{t('actions')}</h3>
      <p>
        <a className="button" href={approvedActionsCSV} download>
          {t('exportApproved')}
        </a>
      </p>
      {actions.length > 0 && (
        <table>
          <tbody>
            {actions.map((a) => (
              <tr key={a.action_id}>
                <td>
                  {a.action_type} {a.resource_id} <span className="muted">{a.summary}</span>
                </td>
                <td className="num">{formatMoney(a.monthly_savings, a.currency, locale)}</td>
                <td>
                  {a.risk} · {a.status}
                  {a.change_ref && <span className="muted"> · {a.change_ref}</span>}
                </td>
                <td>
                  {can('actions:propose') && a.status === 'proposed' && a.proposed_by === userID && (
                    <button type="button" onClick={() => void act(submitAction(a.action_id))}>
                      {t('submitForApproval')}
                    </button>
                  )}
                  {can('actions:implement') && a.status === 'approved' && (
                    <button
                      type="button"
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
            ))}
          </tbody>
        </table>
      )}
      {can('findings:manage') && <OwnerSettings t={t} />}
    </section>
  )
}

function OwnerSettings({ t }: { t: Props['t'] }) {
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
    <form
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
      <h3>{t('ownerSettings')}</h3>
      {notice && <p role="status">{notice}</p>}
      <div className="toolbar">
        <label>
          {t('ownerTagKey')}{' '}
          <input aria-label={t('ownerTagKey')} value={owners.tag_key} onChange={(e) => setOwnersState({ ...owners, tag_key: e.target.value })} />
        </label>
      </div>
      <textarea aria-label={t('ownerMappings')} rows={4} cols={60} value={text} onChange={(e) => setText(e.target.value)} placeholder="<tag-value>=<user e-mail>" />
      <div>
        <button type="submit">{t('save')}</button>
      </div>
    </form>
  )
}
