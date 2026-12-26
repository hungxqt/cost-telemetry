import { useEffect, useRef, useState } from 'react'

import { askAssistant, getAssistantStatus, getConversation, listConversations, type AssistantStatus, type Conversation } from '../api/client'
import type { MessageKey } from '../i18n'

type Props = { t: (key: MessageKey) => string }

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

export function AssistantPage({ t }: Props) {
  const [status, setStatus] = useState<AssistantStatus | null>(null)
  const [conversations, setConversations] = useState<Conversation[]>([])
  const [current, setCurrent] = useState<Conversation | null>(null)
  const [question, setQuestion] = useState('')
  const [notice, setNotice] = useState('')
  const timer = useRef<number | undefined>(undefined)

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
    return <p>{t('assistantDisabled')}</p>
  }
  return (
    <section aria-labelledby="assistant-title" className="assistant">
      <h2 id="assistant-title">{t('navAssistant')}</h2>
      {status && (
        <p className="muted">
          {status.model_id} · {status.region} · {status.routing}
          {status.guardrail && ` · ${t('guardrailOn')}`}
        </p>
      )}
      {notice && <p role="alert">{notice}</p>}
      <div className="toolbar">
        <button type="button" onClick={() => setCurrent(null)}>
          {t('newConversation')}
        </button>
        {conversations.slice(0, 8).map((c) => (
          <button key={c.conversation_id} type="button" className="link" onClick={() => load(c.conversation_id)}>
            {c.title}
          </button>
        ))}
      </div>
      <div className="scroll" aria-live="polite">
        {(current?.messages ?? []).map((m) => (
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
        className="toolbar"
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
        <input aria-label={t('askQuestion')} placeholder={t('askQuestion')} maxLength={2000} size={70} value={question} onChange={(e) => setQuestion(e.target.value)} />
        <button type="submit">{t('send')}</button>
      </form>
      <p className="muted">{t('assistantNote')}</p>
    </section>
  )
}
