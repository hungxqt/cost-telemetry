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
import { Icon } from '../components/Icon'
import { Badge, Card, EmptyState, Field, Menu, Notice, PageHeader, StatusBadge, TabPanel, Tabs, statusLabel, toneOf, type T, type TabItem } from '../components/ui'
import { initials, shortDateTime } from '../format'
import type { Locale, MessageKey } from '../i18n'

type Props = { locale: Locale; t: T; permissions: readonly string[]; userID: string | undefined }
type Tab = 'users' | 'approvals' | 'channels' | 'audit'

const roles: Role[] = ['viewer', 'finops_analyst', 'app_owner', 'operations', 'approver', 'tenant_admin']

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

function roleLabel(t: T, role: string): string {
  return t(`role_${role}` as MessageKey)
}

export function AdminPage({ locale, t, permissions, userID }: Props) {
  const can = (p: string) => permissions.includes(p)
  const [refresh, setRefresh] = useState(0)
  const [pending, setPending] = useState(0)
  const reload = () => setRefresh((n) => n + 1)
  const tabs: TabItem<Tab>[] = []
  if (can('users:read')) tabs.push({ id: 'users', label: t('users'), icon: 'user' })
  if (can('approvals:read')) tabs.push({ id: 'approvals', label: t('approvals'), icon: 'check', count: pending })
  if (can('notifications:manage')) tabs.push({ id: 'channels', label: t('notificationChannels'), icon: 'bell' })
  if (can('audit:read')) tabs.push({ id: 'audit', label: t('auditLog'), icon: 'shieldCheck' })
  const [tab, setTab] = useState<Tab>(() => tabs[0]?.id ?? 'users')

  return (
    <section aria-labelledby="admin-title" className="page">
      <PageHeader id="admin-title" title={t('navAdmin')} subtitle={t('subAdmin')} />
      <Tabs prefix="admin" label={t('adminSections')} tabs={tabs} value={tab} onChange={setTab} />
      {can('users:read') && (
        <TabPanel prefix="admin" id="users" active={tab === 'users'}>
          <Users locale={locale} t={t} canManage={can('users:manage')} userID={userID} refresh={refresh} onChange={reload} />
        </TabPanel>
      )}
      {can('approvals:read') && (
        <TabPanel prefix="admin" id="approvals" active={tab === 'approvals'}>
          <Approvals locale={locale} t={t} canDecide={can('approvals:decide')} userID={userID} refresh={refresh} onChange={reload} onCount={setPending} />
        </TabPanel>
      )}
      {can('notifications:manage') && (
        <TabPanel prefix="admin" id="channels" active={tab === 'channels'}>
          <Channels locale={locale} t={t} />
        </TabPanel>
      )}
      {can('audit:read') && (
        <TabPanel prefix="admin" id="audit" active={tab === 'audit'}>
          <Audit locale={locale} t={t} refresh={refresh} />
        </TabPanel>
      )}
    </section>
  )
}

function Users({
  locale,
  t,
  canManage,
  userID,
  refresh,
  onChange,
}: {
  locale: Locale
  t: T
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
    <>
      {notice && <Notice role="status">{notice}</Notice>}
      <Card
        icon="user"
        title={t('users')}
        subtitle={data ? String(data.users.length) : undefined}
        className="flush"
        footer={
          canManage && (
            <form
              className="inline-form"
              onSubmit={(e) => {
                e.preventDefault()
                void act(createUser(email, name, [role]).then((r) => r.change)).then(() => {
                  setEmail('')
                  setName('')
                })
              }}
            >
              <Field label={t('email')} grow>
                <input type="email" required value={email} onChange={(e) => setEmail(e.target.value)} />
              </Field>
              <Field label={t('displayName')} grow>
                <input value={name} onChange={(e) => setName(e.target.value)} />
              </Field>
              <Field label={t('roles')}>
                <select value={role} onChange={(e) => setRole(e.target.value as Role)}>
                  {roles.map((r) => (
                    <option key={r} value={r}>
                      {roleLabel(t, r)}
                    </option>
                  ))}
                </select>
              </Field>
              <button type="submit" className="primary">
                <Icon name="plus" />
                {t('addUser')}
              </button>
            </form>
          )
        }
      >
        <div className="table-wrap">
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
              {data?.users.map((u) => {
                const editable = canManage && u.user_id !== userID
                const grantable = roles.filter((r) => !u.roles.includes(r))
                return (
                  <tr key={u.user_id}>
                    <td>
                      <div className="row">
                        <span className="avatar" aria-hidden="true">
                          {initials(u.email)}
                        </span>
                        <div>
                          <span className="cell-main">{u.email}</span>
                          <span className="cell-sub">
                            {u.display_name}
                            {u.last_login_at && ` · ${shortDateTime(u.last_login_at, locale)}`}
                          </span>
                        </div>
                      </div>
                    </td>
                    <td>
                      <div className="chips">
                        {u.roles.length === 0 && <span className="muted">—</span>}
                        {u.roles.map((r) => (
                          <span key={r} className="chip">
                            {roleLabel(t, r)}
                            {editable && (
                              <button type="button" aria-label={`${t('revoke')} ${roleLabel(t, r)} ${u.email}`} onClick={() => void act(changeRoles(u.user_id, [], [r as Role]))}>
                                <Icon name="close" size={12} />
                              </button>
                            )}
                          </span>
                        ))}
                      </div>
                    </td>
                    <td>
                      <StatusBadge t={t} status={u.status} />
                    </td>
                    {canManage && (
                      <td className="actions">
                        {editable && (
                          <>
                            {grantable.length > 0 && (
                              <select aria-label={`${t('grant')} ${u.email}`} value="" onChange={(e) => e.target.value && void act(changeRoles(u.user_id, [e.target.value as Role], []))}>
                                <option value="">{t('grantRole')}</option>
                                {grantable.map((r) => (
                                  <option key={r} value={r}>
                                    {roleLabel(t, r)}
                                  </option>
                                ))}
                              </select>
                            )}
                            <button type="button" className={u.status === 'active' ? 'sm danger' : 'sm'} onClick={() => void act(setLocked(u.user_id, u.status === 'active'))}>
                              <Icon name="lock" size={14} />
                              {u.status === 'active' ? t('lock') : t('unlock')}
                            </button>
                          </>
                        )}
                      </td>
                    )}
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      </Card>
    </>
  )
}

function Approvals({
  locale,
  t,
  canDecide,
  userID,
  refresh,
  onChange,
  onCount,
}: {
  locale: Locale
  t: T
  canDecide: boolean
  userID: string | undefined
  refresh: number
  onChange: () => void
  onCount: (n: number) => void
}) {
  const [items, setItems] = useState<Approval[] | null>(null)
  const [notice, setNotice] = useState('')
  const [reasons, setReasons] = useState<Record<string, string>>({})

  useEffect(() => {
    const controller = new AbortController()
    listApprovals(controller.signal)
      .then((r) => {
        setItems(r.approvals)
        onCount(r.approvals.filter((a) => a.status === 'pending').length)
      })
      .catch((err: unknown) => controller.signal.aborted || setNotice(message(err)))
    return () => controller.abort()
  }, [refresh, onCount])

  const decide = (id: string, approve: boolean) =>
    decideApproval(id, approve, reasons[id] ?? '')
      .then(() => {
        setNotice(t('done'))
        onChange()
      })
      .catch((err: unknown) => setNotice(message(err)))

  return (
    <>
      {notice && <Notice role="status">{notice}</Notice>}
      {items?.length === 0 && (
        <Card>
          <EmptyState icon="check" title={t('noApprovals')} />
        </Card>
      )}
      <div className="feed">
        {items?.map((a) => (
          <article key={a.request_id} className={`feed-item tone-${toneOf(a.status)}`} aria-label={a.summary}>
            <div className="feed-head">
              <div>
                <p className="feed-title">{a.summary}</p>
                <div className="feed-meta">
                  <Badge tone="info">{a.kind}</Badge>
                  <span>
                    <Icon name="clock" size={14} />
                    {t('requestedAt')}: {shortDateTime(a.requested_at, locale)}
                  </span>
                  <span>
                    {t('expiresAt')}: {shortDateTime(a.expires_at, locale)}
                  </span>
                </div>
              </div>
              <StatusBadge t={t} status={a.status} />
            </div>
            {canDecide && a.requested_by !== userID && a.status === 'pending' && (
              <div className="feed-foot">
                <input aria-label={t('reason')} placeholder={t('reason')} value={reasons[a.request_id] ?? ''} onChange={(e) => setReasons({ ...reasons, [a.request_id]: e.target.value })} />
                <button type="button" className="sm primary" onClick={() => void decide(a.request_id, true)}>
                  <Icon name="check" size={14} />
                  {t('approve')}
                </button>
                <button type="button" className="sm danger" onClick={() => void decide(a.request_id, false)}>
                  {t('reject')}
                </button>
              </div>
            )}
          </article>
        ))}
      </div>
    </>
  )
}

function Audit({ locale, t, refresh }: { locale: Locale; t: T; refresh: number }) {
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
    <Card
      icon="shieldCheck"
      title={t('auditLog')}
      className="flush"
      actions={
        <>
          {check && (
            <Badge tone={check.valid ? 'success' : 'danger'} dot>
              <span role="status">{check.valid ? `${t('chainValid')} (${check.events})` : `${t('chainBroken')} ${check.broken_at ?? ''}`}</span>
            </Badge>
          )}
          <button type="button" className="sm" onClick={() => verifyAudit().then(setCheck).catch((err: unknown) => setNotice(message(err)))}>
            <Icon name="shieldCheck" size={14} />
            {t('verifyChain')}
          </button>
        </>
      }
    >
      {notice && (
        <Notice tone="danger" role="alert">
          {notice}
        </Notice>
      )}
      <div className="table-wrap">
        <table>
          <thead>
            <tr>
              <th className="num">#</th>
              <th>{t('time')}</th>
              <th>{t('action')}</th>
              <th>{t('outcome')}</th>
              <th>{t('actor')}</th>
              <th>{t('target')}</th>
            </tr>
          </thead>
          <tbody>
            {data?.events
              .slice()
              .reverse()
              .map((e) => (
                <tr key={e.seq}>
                  <td className="num muted">{e.seq}</td>
                  <td>{shortDateTime(e.occurred_at, locale)}</td>
                  <td className="mono">{e.action}</td>
                  <td>
                    <StatusBadge t={t} status={e.outcome} />
                  </td>
                  <td className="muted">
                    {e.actor_type}:{e.actor_id}
                  </td>
                  <td className="muted">{e.target_id}</td>
                </tr>
              ))}
          </tbody>
        </table>
      </div>
    </Card>
  )
}

function Channels({ locale, t }: { locale: Locale; t: T }) {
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
    <>
      {notice && <Notice role="status">{notice}</Notice>}
      {secret && (
        <Notice tone="warning" role="alert">
          {t('signingSecretOnce')} <code>{secret}</code>
        </Notice>
      )}
      <Card
        icon="bell"
        title={t('notificationChannels')}
        className="flush"
        footer={
          <form
            className="inline-form"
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
            <Field label={t('channelKind')}>
              <select value={draft.kind} onChange={(e) => setDraft({ ...draft, kind: e.target.value as ChannelInput['kind'] })}>
                <option value="email">E-mail</option>
                <option value="webhook">Webhook</option>
                <option value="teams">Microsoft Teams</option>
              </select>
            </Field>
            <Field label={t('displayName')}>
              <input required value={draft.display_name} onChange={(e) => setDraft({ ...draft, display_name: e.target.value })} />
            </Field>
            <Field label={t('channelTarget')} grow>
              <input required value={draft.target} onChange={(e) => setDraft({ ...draft, target: e.target.value })} />
            </Field>
            <Field label={t('minSeverity')}>
              <select value={draft.min_severity} onChange={(e) => setDraft({ ...draft, min_severity: e.target.value as NonNullable<ChannelInput['min_severity']> })}>
                <option value="info">{statusLabel(t, 'info')}</option>
                <option value="warning">{statusLabel(t, 'warning')}</option>
                <option value="critical">{statusLabel(t, 'critical')}</option>
              </select>
            </Field>
            <Field label={t('language')}>
              <select value={draft.locale} onChange={(e) => setDraft({ ...draft, locale: e.target.value as NonNullable<ChannelInput['locale']> })}>
                <option value="vi">Tiếng Việt</option>
                <option value="en">English</option>
              </select>
            </Field>
            <button type="submit" className="primary">
              <Icon name="plus" />
              {t('addChannel')}
            </button>
          </form>
        }
      >
        {data?.channels.length === 0 && <EmptyState icon="bell" title={t('noChannels')} />}
        {data && data.channels.length > 0 && (
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{t('channel')}</th>
                  <th>{t('channelTarget')}</th>
                  <th>{t('minSeverity')}</th>
                  <th>{t('status')}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {data.channels.map((c) => (
                  <tr key={c.channel_id}>
                    <td>
                      <span className="cell-main">{c.display_name}</span>
                      <span className="cell-sub">
                        {c.kind} · {c.locale.toUpperCase()}
                      </span>
                    </td>
                    <td className="muted">{c.target}</td>
                    <td>
                      <Badge tone={toneOf(c.min_severity)}>{statusLabel(t, c.min_severity)}+</Badge>
                      <span className="cell-sub">{c.event_types.length === 0 ? '*' : c.event_types.join(', ')}</span>
                    </td>
                    <td>
                      <StatusBadge t={t} status={c.enabled ? 'active' : 'disabled'} />
                    </td>
                    <td className="actions">
                      <Menu
                        label={`${t('actionsMenu')} ${c.display_name}`}
                        className="icon-btn sm ghost"
                        trigger={<Icon name="more" />}
                        items={[
                          { label: t('sendTest'), icon: 'send', onSelect: () => void act(testChannel(c.channel_id), t('testQueued')) },
                          { label: c.enabled ? t('disable') : t('enable'), icon: c.enabled ? 'lock' : 'check', onSelect: () => void act(updateChannel(c.channel_id, { enabled: !c.enabled })) },
                          { kind: 'separator' },
                          { label: t('remove'), icon: 'trash', danger: true, onSelect: () => void act(deleteChannel(c.channel_id)) },
                        ]}
                      />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {deliveries && deliveries.deliveries.length > 0 && (
        <Card icon="send" title={t('deliveries')} className="flush">
          <div className="table-wrap">
            <table>
              <thead>
                <tr>
                  <th>{t('time')}</th>
                  <th>{t('channel')}</th>
                  <th>{t('event')}</th>
                  <th>{t('status')}</th>
                  <th className="num">{t('attempts')}</th>
                </tr>
              </thead>
              <tbody>
                {deliveries.deliveries.map((d) => (
                  <tr key={d.delivery_id}>
                    <td>{shortDateTime(d.created_at, locale)}</td>
                    <td>{d.channel_name}</td>
                    <td className="mono">{d.event_type}</td>
                    <td>
                      <StatusBadge t={t} status={d.status} />
                      {d.last_error && <span className="cell-sub">{d.last_error}</span>}
                    </td>
                    <td className="num">{d.attempts}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      )}
    </>
  )
}
