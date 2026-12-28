import { useEffect, useRef, useState } from 'react'

import { askAssistant, getAssistantStatus, getConversation, listConversations, type AssistantStatus, type Conversation } from '../api/client'
import { Icon } from '../components/Icon'
import { Badge, Card, EmptyState, Notice, PageHeader, type T } from '../components/ui'
import type { MessageKey } from '../i18n'

type Props = { t: T }

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

const suggestions: MessageKey[] = ['asSuggest1', 'asSuggest2', 'asSuggest3', 'asSuggest4']

export function AssistantPage({ t }: Props) {
  const [status, setStatus] = useState<AssistantStatus | null>(null)
  const [conversations, setConversations] = useState<Conversation[]>([])
  const [current, setCurrent] = useState<Conversation | null>(null)
  const [question, setQuestion] = useState('')
  const [notice, setNotice] = useState('')
  const timer = useRef<number | undefined>(undefined)
  const form = useRef<HTMLFormElement>(null)

  useEffect(() => {
    const controller = new AbortController()
    getAssistantStatus(controller.signal)
      .then(setStatus)
      .catch((err: unknown) => controller.signal.aborted || setNotice(message(err)))
    listConversations(controller.signal)
      .then((r) => setConversations(r.conversations))
      .catch(() => undefined)
    return () => {
      controller.abort()
      window.clearTimeout(timer.current)
    }
  }, [])

  // Polls the conversation until no answer is pending.
  const load = (id: string, attempt = 0) => {
    getConversation(id)
      .then((c) => {
        setCurrent(c)
        if ((c.messages ?? []).some((m) => m.status === 'pending') && attempt < 60) {
          timer.current = window.setTimeout(() => load(id, attempt + 1), 2000)
        }
      })
      .catch((err: unknown) => setNotice(message(err)))
  }

  if (status && !status.enabled) {
    return (
      <section aria-labelledby="assistant-title" className="page">
        <PageHeader id="assistant-title" title={t('navAssistant')} subtitle={t('subAssistant')} />
        <Card>
          <EmptyState icon="assistant" title={t('assistantDisabled')} />
        </Card>
      </section>
    )
  }

  const messages = current?.messages ?? []
  return (
    <section aria-labelledby="assistant-title" className="page">
      <PageHeader
        id="assistant-title"
        title={t('navAssistant')}
        subtitle={t('subAssistant')}
        actions={
          status && (
            <span className="row">
              <span className="chip">
                {status.model_id} · {status.region} · {status.routing}
              </span>
              {status.guardrail && (
                <Badge tone="success" dot>
                  {t('guardrailOn')}
                </Badge>
              )}
            </span>
          )
        }
      />
      {notice && (
        <Notice tone="danger" role="alert">
          {notice}
        </Notice>
      )}
      <div className="grid side">
        <Card
          icon="assistant"
          title={t('asConversations')}
          actions={
            <button type="button" className="sm primary" onClick={() => setCurrent(null)}>
              <Icon name="plus" size={14} />
              {t('newConversation')}
            </button>
          }
        >
          {conversations.length === 0 ? (
            <p className="muted">{t('asNoConversations')}</p>
          ) : (
            <ul className="conversation-list">
              {conversations.slice(0, 20).map((c) => (
                <li key={c.conversation_id}>
                  <button type="button" aria-current={current?.conversation_id === c.conversation_id ? 'true' : undefined} onClick={() => load(c.conversation_id)}>
                    {c.title}
                  </button>
                </li>
              ))}
            </ul>
          )}
        </Card>

        <section className="card chat" aria-label={t('navAssistant')}>
          <div className="card-head">
            <div className="card-title">
              <span className="card-icon">
                <Icon name="sparkle" />
              </span>
              <p className="muted">{t('assistantNote')}</p>
            </div>
          </div>
          <div className="chat-log" aria-live="polite">
            {messages.length === 0 && (
              <div className="stack">
                <EmptyState icon="sparkle" title={t('asEmpty')} />
                <p className="section-title">{t('asTry')}</p>
                <div className="suggestions">
                  {suggestions.map((k) => (
                    <button key={k} type="button" onClick={() => setQuestion(t(k))}>
                      <Icon name="sparkle" size={16} />
                      {t(k)}
                    </button>
                  ))}
                </div>
              </div>
            )}
            {messages.map((m) => (
              <div key={m.message_id} className={`bubble ${m.role}`}>
                <div>{m.status === 'pending' ? t('thinking') : m.content}</div>
                {m.role === 'assistant' && m.citations.length > 0 && (
                  <div className="muted">
                    {t('sources')}: {m.citations.map((c) => c.tool + (c.error ? ' (×)' : '')).join(', ')}
                  </div>
                )}
              </div>
            ))}
          </div>
          <form
            ref={form}
            className="composer"
            onSubmit={(e) => {
              e.preventDefault()
              const q = question.trim()
              if (!q) return
              askAssistant(q, current?.conversation_id)
                .then((r) => {
                  setQuestion('')
                  setNotice('')
                  load(r.conversation_id)
                  if (!current) {
                    listConversations()
                      .then((l) => setConversations(l.conversations))
                      .catch(() => undefined)
                  }
                })
                .catch((err: unknown) => setNotice(message(err)))
            }}
          >
            <textarea
              aria-label={t('askQuestion')}
              placeholder={`${t('askQuestion')} · ${t('asEnterHint')}`}
              maxLength={2000}
              rows={2}
              value={question}
              onChange={(e) => setQuestion(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && !e.shiftKey) {
                  e.preventDefault()
                  form.current?.requestSubmit()
                }
              }}
            />
            <button type="submit" className="primary">
              <Icon name="send" />
              {t('send')}
            </button>
          </form>
        </section>
      </div>
    </section>
  )
}
