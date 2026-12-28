import { useCallback, useEffect, useState } from 'react'

import { createTicket, getTicket, listTickets, rollbackTicket, setChecklistItem, updateTicket, type Ticket, type TicketUpdate } from '../api/client'
import { Icon } from '../components/Icon'
import { Badge, Card, EmptyState, Field, Notice, PageHeader, statusLabel, Switch, type T, type Tone } from '../components/ui'
import { shortDateTime } from '../format'
import type { Locale, MessageKey } from '../i18n'

type Props = { locale: Locale; t: T; permissions: string[]; userID?: string | undefined }
type Priority = 'p1' | 'p2' | 'p3' | 'p4'

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

const nextStatus: Record<string, NonNullable<TicketUpdate['status']>[]> = {
  open: ['in_progress', 'resolved', 'cancelled'],
  in_progress: ['resolved', 'cancelled'],
  resolved: ['in_progress', 'closed'],
}

const priorityTone: Record<string, Tone> = { p1: 'danger', p2: 'warning', p3: 'info', p4: 'neutral' }
const statusTone: Record<string, Tone> = { open: 'warning', in_progress: 'info', resolved: 'success', closed: 'neutral', cancelled: 'neutral', rolled_back: 'danger' }

// TicketsPage tracks operational tickets with SLA, checklist and follow-ups (F12).
export function TicketsPage({ locale, t, permissions, userID }: Props) {
  const canManage = permissions.includes('tickets:manage')
  const canRespond = permissions.includes('tickets:respond')
  const [mine, setMine] = useState(!canManage)
  const [tickets, setTickets] = useState<Ticket[] | null>(null)
  const [open, setOpen] = useState<Ticket | null>(null)
  const [creating, setCreating] = useState(false)
  const [notice, setNotice] = useState('')
  const [title, setTitle] = useState('')
  const [priority, setPriority] = useState<Priority>('p3')
  const [actionID, setActionID] = useState('')
  const [comment, setComment] = useState('')

  const reload = useCallback(
    (signal?: AbortSignal) => {
      listTickets({ mine }, signal)
        .then((r) => setTickets(r.tickets))
        .catch((err: unknown) => signal?.aborted || setNotice(message(err)))
    },
    [mine],
  )
  useEffect(() => {
    const controller = new AbortController()
    reload(controller.signal)
    return () => controller.abort()
  }, [reload])

  const apply = (p: Promise<Ticket>) => {
    setNotice('')
    p.then((x) => {
      setOpen(x)
      reload()
    }).catch((err: unknown) => setNotice(message(err)))
  }
  const select = (id: string) =>
    getTicket(id)
      .then(setOpen)
      .catch((err: unknown) => setNotice(message(err)))
  const date = (s?: string) => shortDateTime(s, locale)
  const mayWork = (x: Ticket) => canManage || (canRespond && x.assignee_id === userID)
  const statusText = (s: string) => t(`tk_${s}` as MessageKey)

  return (
    <section aria-labelledby="tickets-title" className="page">
      <PageHeader
        id="tickets-title"
        title={t('navTickets')}
        subtitle={t('subTickets')}
        actions={
          <>
            <Switch label={t('tkMine')} checked={mine} onChange={setMine} />
            {canManage && (
              <button type="button" className="primary" aria-expanded={creating} onClick={() => setCreating(!creating)}>
                <Icon name={creating ? 'close' : 'plus'} />
                {t('tkNew')}
              </button>
            )}
          </>
        }
      />
      {notice && (
        <Notice tone="danger" role="alert">
          {notice}
        </Notice>
      )}
      {canManage && creating && (
        <Card icon="plus" title={t('tkNew')}>
          <form
            aria-label={t('tkNew')}
            onSubmit={(e) => {
              e.preventDefault()
              apply(createTicket({ title, priority, locale, ...(actionID ? { action_id: actionID } : {}), ...(userID ? { assignee_id: userID } : {}) }))
              setTitle('')
              setActionID('')
              setCreating(false)
            }}
          >
            <div className="form-grid">
              <Field label={t('tkTitle')} grow>
                <input value={title} onChange={(e) => setTitle(e.target.value)} required minLength={3} />
              </Field>
              <Field label={t('tkPriority')}>
                <select value={priority} onChange={(e) => setPriority(e.target.value as Priority)}>
                  {['p1', 'p2', 'p3', 'p4'].map((p) => (
                    <option key={p} value={p}>
                      {p.toUpperCase()}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label={t('tkActionID')}>
                <input value={actionID} onChange={(e) => setActionID(e.target.value)} />
              </Field>
              <div className="form-actions">
                <button type="submit" className="primary">
                  {t('tkCreate')}
                </button>
              </div>
            </div>
          </form>
        </Card>
      )}

      <div className="grid side">
        <Card icon="tickets" title={t('navTickets')} subtitle={tickets ? String(tickets.length) : undefined} className="flush">
          {tickets?.length === 0 && <EmptyState icon="tickets" title={t('tkNone')} />}
          {tickets && tickets.length > 0 && (
            <ul className="ticket-list">
              {tickets.map((x) => (
                <li key={x.ticket_id} aria-current={open?.ticket_id === x.ticket_id ? 'true' : undefined} onClick={() => void select(x.ticket_id)}>
                  <div className="row between">
                    <span className="ticket-no">#{x.ticket_no}</span>
                    <span className="row">
                      <Badge tone={priorityTone[x.priority] ?? 'neutral'}>{x.priority.toUpperCase()}</Badge>
                      <Badge tone={statusTone[x.status] ?? 'neutral'} dot>
                        {statusText(x.status)}
                      </Badge>
                    </span>
                  </div>
                  <button
                    type="button"
                    className="link"
                    onClick={(e) => {
                      e.stopPropagation()
                      void select(x.ticket_id)
                    }}
                  >
                    {x.title}
                  </button>
                  <div className="feed-meta">
                    <span>
                      <Icon name="clock" size={14} />
                      {date(x.resolve_due_at)}
                    </span>
                    {(x.response_breached || x.resolve_breached) && <Badge tone="danger">{t('tkBreached')}</Badge>}
                    {x.assignee_email && (
                      <span>
                        <Icon name="user" size={14} />
                        {x.assignee_email}
                      </span>
                    )}
                  </div>
                </li>
              ))}
            </ul>
          )}
        </Card>

        {open ? (
          <Card
            icon="tickets"
            title={`#${open.ticket_no} ${open.title}`}
            actions={
              <span className="row">
                <Badge tone={priorityTone[open.priority] ?? 'neutral'}>{open.priority.toUpperCase()}</Badge>
                <Badge tone={statusTone[open.status] ?? 'neutral'} dot>
                  {statusText(open.status)}
                </Badge>
              </span>
            }
          >
            <article aria-label={open.title} className="stack">
              {open.description && <p>{open.description}</p>}
              <dl className="kv">
                <dt>{t('tkResponseDue')}</dt>
                <dd>
                  {date(open.response_due_at)} {open.response_breached && <Badge tone="danger">{t('tkOverdue')}</Badge>}
                </dd>
                <dt>{t('tkDue')}</dt>
                <dd>
                  {date(open.resolve_due_at)} {open.resolve_breached && <Badge tone="danger">{t('tkOverdue')}</Badge>}
                </dd>
                <dt>{t('tkAssignee')}</dt>
                <dd>{open.assignee_email ?? '—'}</dd>
              </dl>
              {mayWork(open) && (nextStatus[open.status] ?? []).length > 0 && (
                <div className="row">
                  {(nextStatus[open.status] ?? [])
                    .filter((s) => canManage || (s !== 'cancelled' && s !== 'closed'))
                    .map((s) => (
                      <button key={s} type="button" className={s === 'resolved' || s === 'closed' ? 'sm primary' : 'sm'} onClick={() => apply(updateTicket(open.ticket_id, { status: s }))}>
                        {statusText(s)}
                      </button>
                    ))}
                </div>
              )}

              <p className="section-title">{t('tkChecklist')}</p>
              <ul className="checklist">
                {(open.checklist ?? []).map((it) => (
                  <li key={it.item_no}>
                    <label>
                      <input
                        type="checkbox"
                        disabled={!mayWork(open)}
                        checked={Boolean(it.done_at)}
                        onChange={(e) => apply(setChecklistItem(open.ticket_id, it.item_no, e.target.checked))}
                      />
                      {it.text}
                    </label>
                  </li>
                ))}
              </ul>

              {(open.followups ?? []).length > 0 && (
                <>
                  <p className="section-title">{t('tkFollowups')}</p>
                  <ul className="item-list">
                    {(open.followups ?? []).map((f) => (
                      <li key={f.day}>
                        <span className="cell-main">{`D+${f.day}: ${statusLabel(t, f.status)}`}</span>
                        <span className="muted">
                          {date(f.due_at)}
                          {f.status === 'done' && ` · ${JSON.stringify(f.observed)}`}
                        </span>
                      </li>
                    ))}
                  </ul>
                </>
              )}

              <p className="section-title">{t('tkTimeline')}</p>
              <ol className="timeline">
                {(open.events ?? []).map((ev, i) => (
                  <li key={i}>
                    <time dateTime={ev.created_at}>{date(ev.created_at)}</time>
                    <strong>{ev.actor_email || 'system'}</strong> · {ev.kind} {ev.body}
                  </li>
                ))}
              </ol>
              {mayWork(open) && (
                <form
                  className="inline-form"
                  onSubmit={(e) => {
                    e.preventDefault()
                    apply(updateTicket(open.ticket_id, { comment }))
                    setComment('')
                  }}
                >
                  <Field label={t('tkComment')} grow>
                    <input value={comment} onChange={(e) => setComment(e.target.value)} required />
                  </Field>
                  <button type="submit" className="primary">
                    <Icon name="send" />
                    {t('send')}
                  </button>
                </form>
              )}
              {canManage && permissions.includes('actions:implement') && open.kind === 'action' && ['in_progress', 'resolved', 'closed'].includes(open.status) && (
                <div>
                  <button
                    type="button"
                    className="danger"
                    onClick={() => {
                      const reason = window.prompt(t('tkRollbackReason'))
                      if (reason) apply(rollbackTicket(open.ticket_id, reason))
                    }}
                  >
                    {t('tkRollback')}
                  </button>
                </div>
              )}
            </article>
          </Card>
        ) : (
          <Card>
            <EmptyState icon="tickets" title={t('tkSelect')} />
          </Card>
        )}
      </div>
    </section>
  )
}
