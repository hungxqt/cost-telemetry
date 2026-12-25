import { useEffect, useState } from 'react'

import {
  changeRoles,
  createChannel,
  createUser,
  decideApproval,
  deleteChannel,
  listApprovals,
  listAudit,
  listChannels,
  listDeliveries,
  listUsers,
  setLocked,
  testChannel,
  updateChannel,
  verifyAudit,
  type Approval,
  type AuditList,
  type AuditVerification,
  type ChannelInput,
  type ChannelList,
  type DeliveryList,
  type Role,
  type UserList,
} from '../api/client'
import type { MessageKey } from '../i18n'

type Props = { t: (key: MessageKey) => string; permissions: readonly string[]; userID: string | undefined }

const roles: Role[] = ['viewer', 'finops_analyst', 'app_owner', 'operations', 'approver', 'tenant_admin']

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

export function AdminPage({ t, permissions, userID }: Props) {
  const can = (p: string) => permissions.includes(p)
  const [refresh, setRefresh] = useState(0)
  const reload = () => setRefresh((n) => n + 1)
  return (
    <section aria-labelledby="admin-title">
      <h2 id="admin-title">{t('navAdmin')}</h2>
      {can('users:read') && <Users t={t} canManage={can('users:manage')} userID={userID} refresh={refresh} onChange={reload} />}
      {can('approvals:read') && <Approvals t={t} canDecide={can('approvals:decide')} userID={userID} refresh={refresh} onChange={reload} />}
      {can('notifications:manage') && <Channels t={t} />}
      {can('audit:read') && <Audit t={t} refresh={refresh} />}
    </section>
  )
}

function Users({
  t,
  canManage,
  userID,
  refresh,
  onChange,
}: {
  t: Props['t']
  canManage: boolean
  userID: string | undefined
  refresh: number
  onChange: () => void
}) {
  const [data, setData] = useState<UserList | null>(null)
  const [notice, setNotice] = useState('')
  const [email, setEmail] = useState('')
  const [name, setName] = useState('')
  const [role, setRole] = useState<Role>('viewer')

  useEffect(() => {
    const controller = new AbortController()
    listUsers(controller.signal)
      .then(setData)
      .catch((err: unknown) => controller.signal.aborted || setNotice(message(err)))
    return () => controller.abort()
  }, [refresh])

  const act = (p: Promise<unknown>) =>
    p
      .then((r) => {
        const pending = typeof r === 'object' && r !== null && Boolean((r as { approval?: unknown }).approval)
        setNotice(pending ? t('pendingApproval') : t('done'))
        onChange()
      })
      .catch((err: unknown) => setNotice(message(err)))

  return (
    <div>
      <h3>{t('users')}</h3>
      {notice && <p role="status">{notice}</p>}
      <table>
        <thead>
          <tr>
            <th>{t('email')}</th>
            <th>{t('roles')}</th>
            <th>{t('status')}</th>
            {canManage && <th />}
          </tr>
        </thead>
        <tbody>
          {data?.users.map((u) => (
            <tr key={u.user_id}>
              <td>
                {u.email}
                {u.display_name && <span className="muted"> {u.display_name}</span>}
              </td>
              <td>{u.roles.join(', ') || '—'}</td>
              <td>{u.status}</td>
              {canManage && (
                <td>
                  {u.user_id !== userID && (
                    <>
                      <select aria-label={`${t('grant')} ${u.email}`} value="" onChange={(e) => e.target.value && act(changeRoles(u.user_id, [e.target.value as Role], []))}>
                        <option value="">{t('grant')}…</option>
                        {roles.filter((r) => !u.roles.includes(r)).map((r) => (
                          <option key={r} value={r}>
                            {r}
                          </option>
                        ))}
                      </select>{' '}
                      <select aria-label={`${t('revoke')} ${u.email}`} value="" onChange={(e) => e.target.value && act(changeRoles(u.user_id, [], [e.target.value as Role]))}>
                        <option value="">{t('revoke')}…</option>
                        {u.roles.map((r) => (
                          <option key={r} value={r}>
                            {r}
                          </option>
                        ))}
                      </select>{' '}
                      <button type="button" onClick={() => act(setLocked(u.user_id, u.status === 'active'))}>
                        {u.status === 'active' ? t('lock') : t('unlock')}
                      </button>
                    </>
                  )}
                </td>
              )}
            </tr>
          ))}
        </tbody>
      </table>
      {canManage && (
        <form
          className="toolbar"
          onSubmit={(e) => {
            e.preventDefault()
            void act(createUser(email, name, [role]).then((r) => r.change)).then(() => {
              setEmail('')
              setName('')
            })
          }}
        >
          <input type="email" required placeholder={t('email')} aria-label={t('email')} value={email} onChange={(e) => setEmail(e.target.value)} />
          <input placeholder={t('displayName')} aria-label={t('displayName')} value={name} onChange={(e) => setName(e.target.value)} />
          <select aria-label={t('roles')} value={role} onChange={(e) => setRole(e.target.value as Role)}>
            {roles.map((r) => (
              <option key={r} value={r}>
                {r}
              </option>
            ))}
          </select>
          <button type="submit">{t('addUser')}</button>
        </form>
      )}
    </div>
  )
}

function Approvals({
  t,
  canDecide,
  userID,
  refresh,
  onChange,
}: {
  t: Props['t']
  canDecide: boolean
  userID: string | undefined
  refresh: number
  onChange: () => void
}) {
  const [items, setItems] = useState<Approval[] | null>(null)
  const [notice, setNotice] = useState('')
  const [reasons, setReasons] = useState<Record<string, string>>({})

  useEffect(() => {
    const controller = new AbortController()
    listApprovals(controller.signal)
      .then((r) => setItems(r.approvals))
      .catch((err: unknown) => controller.signal.aborted || setNotice(message(err)))
    return () => controller.abort()
  }, [refresh])

  const decide = (id: string, approve: boolean) =>
    decideApproval(id, approve, reasons[id] ?? '')
      .then(() => {
        setNotice(t('done'))
        onChange()
      })
      .catch((err: unknown) => setNotice(message(err)))

  return (
    <div>
      <h3>{t('approvals')}</h3>
      {notice && <p role="status">{notice}</p>}
      {items?.length === 0 && <p>{t('noApprovals')}</p>}
      <ul>
        {items?.map((a) => (
          <li key={a.request_id}>
            {a.summary} <span className="muted">({a.requested_at.slice(0, 16).replace('T', ' ')})</span>
            {canDecide && a.requested_by !== userID && (
              <>
                {' '}
                <input
                  aria-label={t('reason')}
                  placeholder={t('reason')}
                  value={reasons[a.request_id] ?? ''}
                  onChange={(e) => setReasons({ ...reasons, [a.request_id]: e.target.value })}
                />{' '}
                <button type="button" onClick={() => void decide(a.request_id, true)}>
                  {t('approve')}
                </button>{' '}
                <button type="button" onClick={() => void decide(a.request_id, false)}>
                  {t('reject')}
                </button>
              </>
            )}
          </li>
        ))}
      </ul>
    </div>
  )
}

function Audit({ t, refresh }: { t: Props['t']; refresh: number }) {
  const [data, setData] = useState<AuditList | null>(null)
  const [check, setCheck] = useState<AuditVerification | null>(null)
  const [notice, setNotice] = useState('')

  useEffect(() => {
    const controller = new AbortController()
    listAudit(controller.signal)
      .then(setData)
      .catch((err: unknown) => controller.signal.aborted || setNotice(message(err)))
    return () => controller.abort()
  }, [refresh])

  return (
    <div>
      <h3>{t('auditLog')}</h3>
      <div className="toolbar">
        <button type="button" onClick={() => verifyAudit().then(setCheck).catch((err: unknown) => setNotice(message(err)))}>
          {t('verifyChain')}
        </button>
        {check && (
          <span role="status">{check.valid ? `${t('chainValid')} (${check.events})` : `${t('chainBroken')} ${check.broken_at ?? ''}`}</span>
        )}
        {notice && <span role="alert">{notice}</span>}
      </div>
      <div className="scroll">
        <table>
          <tbody>
            {data?.events
              .slice()
              .reverse()
              .map((e) => (
                <tr key={e.seq}>
                  <td className="num">{e.seq}</td>
                  <td>{e.occurred_at.slice(0, 19).replace('T', ' ')}</td>
                  <td>{e.action}</td>
                  <td>{e.outcome}</td>
                  <td className="muted">
                    {e.actor_type}:{e.actor_id}
                  </td>
                  <td className="muted">{e.target_id}</td>
                </tr>
              ))}
          </tbody>
        </table>
      </div>
    </div>
  )
}

function Channels({ t }: { t: Props['t'] }) {
  const [data, setData] = useState<ChannelList | null>(null)
  const [deliveries, setDeliveries] = useState<DeliveryList | null>(null)
  const [notice, setNotice] = useState('')
  const [secret, setSecret] = useState('')
  const [refresh, setRefresh] = useState(0)
  const [draft, setDraft] = useState<ChannelInput>({ kind: 'email', display_name: '', target: '', min_severity: 'warning', locale: 'vi' })

  useEffect(() => {
    const controller = new AbortController()
    listChannels(controller.signal)
      .then(setData)
      .catch((err: unknown) => controller.signal.aborted || setNotice(message(err)))
    listDeliveries(controller.signal)
      .then(setDeliveries)
      .catch(() => undefined)
    return () => controller.abort()
  }, [refresh])

  const act = (p: Promise<unknown>, done = t('done')) =>
    p
      .then(() => {
        setNotice(done)
        setRefresh((n) => n + 1)
      })
      .catch((err: unknown) => setNotice(message(err)))

  return (
    <div>
      <h3>{t('notificationChannels')}</h3>
      {notice && <p role="status">{notice}</p>}
      {secret && (
        <p role="alert">
          {t('signingSecretOnce')} <code>{secret}</code>
        </p>
      )}
      <table>
        <tbody>
          {data?.channels.map((c) => (
            <tr key={c.channel_id}>
              <td>
                {c.display_name} <span className="muted">({c.kind})</span>
              </td>
              <td className="muted">{c.target}</td>
              <td>
                {c.min_severity}+ · {c.event_types.length === 0 ? '*' : c.event_types.join(', ')} · {c.locale}
              </td>
              <td>
                <button type="button" onClick={() => void act(testChannel(c.channel_id), t('testQueued'))}>
                  {t('sendTest')}
                </button>{' '}
                <button type="button" onClick={() => void act(updateChannel(c.channel_id, { enabled: !c.enabled }))}>
                  {c.enabled ? t('disable') : t('enable')}
                </button>{' '}
                <button type="button" onClick={() => void act(deleteChannel(c.channel_id))}>
                  {t('remove')}
                </button>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      <form
        className="toolbar"
        onSubmit={(e) => {
          e.preventDefault()
          createChannel(draft)
            .then((r) => {
              setSecret(r.signing_secret ?? '')
              setNotice(t('done'))
              setDraft({ ...draft, display_name: '', target: '' })
              setRefresh((n) => n + 1)
            })
            .catch((err: unknown) => setNotice(message(err)))
        }}
      >
        <select aria-label={t('channelKind')} value={draft.kind} onChange={(e) => setDraft({ ...draft, kind: e.target.value as ChannelInput['kind'] })}>
          <option value="email">email</option>
          <option value="webhook">webhook</option>
          <option value="teams">teams</option>
        </select>
        <input required aria-label={t('displayName')} placeholder={t('displayName')} value={draft.display_name} onChange={(e) => setDraft({ ...draft, display_name: e.target.value })} />
        <input required aria-label={t('channelTarget')} placeholder={t('channelTarget')} value={draft.target} onChange={(e) => setDraft({ ...draft, target: e.target.value })} />
        <select
          aria-label={t('minSeverity')}
          value={draft.min_severity}
          onChange={(e) => setDraft({ ...draft, min_severity: e.target.value as NonNullable<ChannelInput['min_severity']> })}
        >
          <option value="info">info</option>
          <option value="warning">warning</option>
          <option value="critical">critical</option>
        </select>
        <select aria-label="locale" value={draft.locale} onChange={(e) => setDraft({ ...draft, locale: e.target.value as NonNullable<ChannelInput['locale']> })}>
          <option value="vi">vi</option>
          <option value="en">en</option>
        </select>
        <button type="submit">{t('addChannel')}</button>
      </form>
      {deliveries && deliveries.deliveries.length > 0 && (
        <>
          <h4>{t('deliveries')}</h4>
          <div className="scroll">
            <table>
              <tbody>
                {deliveries.deliveries.map((d) => (
                  <tr key={d.delivery_id}>
                    <td>{d.created_at.slice(0, 19).replace('T', ' ')}</td>
                    <td>{d.channel_name}</td>
                    <td>{d.event_type}</td>
                    <td>{d.status}</td>
                    <td className="num">{d.attempts}</td>
                    <td className="muted">{d.last_error ?? ''}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
    </div>
  )
}