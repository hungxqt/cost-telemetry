import { useCallback, useEffect, useState } from 'react'

import { createTicket, getTicket, listTickets, rollbackTicket, setChecklistItem, updateTicket, type Ticket, type TicketUpdate } from '../api/client'
import type { Locale, MessageKey } from '../i18n'

type Props = { locale: Locale; t: (key: MessageKey) => string; permissions: string[]; userID?: string | undefined }

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

const nextStatus: Record<string, NonNullable<TicketUpdate['status']>[]> = {
  open: ['in_progress', 'resolved', 'cancelled'],
  in_progress: ['resolved', 'cancelled'],
  resolved: ['in_progress', 'closed'],
}

// TicketsPage tracks operational tickets with SLA, checklist and follow-ups (F12).
export function TicketsPage({ locale, t, permissions, userID }: Props) {
  const canManage = permissions.includes('tickets:manage')
  const canRespond = permissions.includes('tickets:respond')
  const [mine, setMine] = useState(!canManage)
  const [tickets, setTickets] = useState<Ticket[]>([])
  const [open, setOpen] = useState<Ticket | null>(null)
  const [notice, setNotice] = useState('')
  const [title, setTitle] = useState('')
  const [priority, setPriority] = useState<'p1' | 'p2' | 'p3' | 'p4'>('p3')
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
  const date = (s?: string) => (s ? new Date(s).toLocaleString(locale) : '')
  const mayWork = (x: Ticket) => canManage || (canRespond && x.assignee_id === userID)

  return (
    <section aria-labelledby="tickets-title">
      <h2 id="tickets-title">{t('navTickets')}</h2>
      {notice && <p role="alert">{notice}</p>}
      <div className="toolbar">
        <label>
          <input type="checkbox" checked={mine} onChange={(e) => setMine(e.target.checked)} /> {t('tkMine')}
        </label>
      </div>
      {canManage && (
        <form
          className="toolbar"
          aria-label={t('tkNew')}
          onSubmit={(e) => {
            e.preventDefault()
            apply(createTicket({ title, priority, locale, ...(actionID ? { action_id: actionID } : {}), ...(userID ? { assignee_id: userID } : {}) }))
          }}
        >
          <input aria-label={t('tkTitle')} placeholder={t('tkTitle')} value={title} onChange={(e) => setTitle(e.target.value)} required minLength={3} />
          <select aria-label={t('tkPriority')} value={priority} onChange={(e) => setPriority(e.target.value as 'p1' | 'p2' | 'p3' | 'p4')}>
            {['p1', 'p2', 'p3', 'p4'].map((p) => (
              <option key={p} value={p}>
                {p.toUpperCase()}
              </option>
            ))}
          </select>
          <input aria-label={t('tkActionID')} placeholder={t('tkActionID')} value={actionID} onChange={(e) => setActionID(e.target.value)} />
          <button type="submit">{t('tkNew')}</button>
        </form>
      )}
      <table>
        <thead>
          <tr>
            <th>#</th>
            <th>{t('tkTitle')}</th>
            <th>{t('tkPriority')}</th>
            <th>{t('rpStatus')}</th>
            <th>{t('tkDue')}</th>
            <th>{t('tkAssignee')}</th>
          </tr>
        </thead>
        <tbody>
          {tickets.map((x) => (
            <tr key={x.ticket_id}>
              <td>{x.ticket_no}</td>
              <td>
                <button
                  type="button"
                  className="link"
                  onClick={() =>
                    getTicket(x.ticket_id)
                      .then(setOpen)
                      .catch((err: unknown) => setNotice(message(err)))
                  }
                >
                  {x.title}
                </button>
              </td>
              <td>{x.priority.toUpperCase()}</td>
              <td>{t(`tk_${x.status}` as MessageKey)}</td>
              <td>
                {date(x.resolve_due_at)}
                {(x.response_breached || x.resolve_breached) && <strong> {t('tkBreached')}</strong>}
              </td>
              <td>{x.assignee_email ?? ''}</td>
            </tr>
          ))}
        </tbody>
      </table>

      {open && (
        <article aria-label={open.title}>
          <h3>
            #{open.ticket_no} {open.title} · {open.priority.toUpperCase()} · {t(`tk_${open.status}` as MessageKey)}
          </h3>
          {open.description && <p>{open.description}</p>}
          <p className="muted">
            {t('tkResponseDue')}: {date(open.response_due_at)} · {t('tkDue')}: {date(open.resolve_due_at)}
          </p>
          {mayWork(open) && (nextStatus[open.status] ?? []).length > 0 && (
            <div className="toolbar">
              {(nextStatus[open.status] ?? [])
                .filter((s) => canManage || (s !== 'cancelled' && s !== 'closed'))
                .map((s) => (
                  <button key={s} type="button" onClick={() => apply(updateTicket(open.ticket_id, { status: s }))}>
                    {t(`tk_${s}` as MessageKey)}
                  </button>
                ))}
            </div>
          )}
          <h4>{t('tkChecklist')}</h4>
          <ul>
            {(open.checklist ?? []).map((it) => (
              <li key={it.item_no}>
                <label>
                  <input
                    type="checkbox"
                    disabled={!mayWork(open)}
                    checked={Boolean(it.done_at)}
                    onChange={(e) => apply(setChecklistItem(open.ticket_id, it.item_no, e.target.checked))}
                  />{' '}
                  {it.text}
                </label>
              </li>
            ))}
          </ul>
          {(open.followups ?? []).length > 0 && (
            <>
              <h4>{t('tkFollowups')}</h4>
              <ul>
                {(open.followups ?? []).map((f) => (
                  <li key={f.day}>
                    D+{f.day}: {f.status}
                    {f.status === 'done' && ` · ${JSON.stringify(f.observed)}`}
                  </li>
                ))}
              </ul>
            </>
          )}
          <h4>{t('tkTimeline')}</h4>
          <ol>
            {(open.events ?? []).map((ev, i) => (
              <li key={i}>
                {date(ev.created_at)} · {ev.actor_email || 'system'} · {ev.kind} {ev.body}
              </li>
            ))}
          </ol>
          {mayWork(open) && (
            <form
              className="toolbar"
              onSubmit={(e) => {
                e.preventDefault()
                apply(updateTicket(open.ticket_id, { comment }))
                setComment('')
              }}
            >
              <input aria-label={t('tkComment')} placeholder={t('tkComment')} value={comment} onChange={(e) => setComment(e.target.value)} required />
              <button type="submit">{t('send')}</button>
            </form>
          )}
          {canManage && permissions.includes('actions:implement') && open.kind === 'action' && ['in_progress', 'resolved', 'closed'].includes(open.status) && (
            <button
              type="button"
              onClick={() => {
                const reason = window.prompt(t('tkRollbackReason'))
                if (reason) apply(rollbackTicket(open.ticket_id, reason))
              }}
            >
              {t('tkRollback')}
            </button>
          )}
        </article>
      )}
    </section>
  )
}
