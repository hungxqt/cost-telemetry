import { cloneElement, useEffect, useId, useRef, useState, type KeyboardEvent, type ReactElement, type ReactNode } from 'react'

import { addMonths } from '../format'
import { isMessageKey, type MessageKey } from '../i18n'
import { Icon, type IconName } from './Icon'

export type Tone = 'neutral' | 'info' | 'success' | 'warning' | 'danger' | 'accent'
export type T = (key: MessageKey) => string

export function PageHeader({ id, title, subtitle, actions }: { id: string; title: string; subtitle?: ReactNode; actions?: ReactNode }) {
  return (
    <header className="page-header">
      <div className="page-heading">
        <h2 id={id}>{title}</h2>
        {subtitle ? <p className="page-subtitle">{subtitle}</p> : null}
      </div>
      {actions ? <div className="page-actions">{actions}</div> : null}
    </header>
  )
}

export function Card({
  title,
  icon,
  subtitle,
  actions,
  children,
  className,
  footer,
}: {
  title?: string
  icon?: IconName
  subtitle?: ReactNode
  actions?: ReactNode
  children?: ReactNode
  className?: string
  footer?: ReactNode
}) {
  const id = useId()
  return (
    <section className={className ? `card ${className}` : 'card'} aria-labelledby={title ? id : undefined}>
      {title || actions ? (
        <div className="card-head">
          <div className="card-title">
            {icon ? (
              <span className="card-icon">
                <Icon name={icon} />
              </span>
            ) : null}
            <div>
              {title ? <h3 id={id}>{title}</h3> : null}
              {subtitle ? <p className="card-subtitle">{subtitle}</p> : null}
            </div>
          </div>
          {actions ? <div className="card-actions">{actions}</div> : null}
        </div>
      ) : null}
      {children !== undefined && children !== null && children !== false ? <div className="card-body">{children}</div> : null}
      {footer ? <div className="card-foot">{footer}</div> : null}
    </section>
  )
}

export function Stat({
  label,
  value,
  icon,
  footer,
  hero,
  testId,
}: {
  label: string
  value: ReactNode
  icon?: IconName
  footer?: ReactNode
  hero?: boolean
  testId?: string
}) {
  return (
    <div className={hero ? 'stat hero' : 'stat'}>
      <div className="stat-top">
        <span className="stat-label">{label}</span>
        {icon ? (
          <span className="stat-icon">
            <Icon name={icon} />
          </span>
        ) : null}
      </div>
      <div className="stat-value" data-testid={testId}>
        {value}
      </div>
      {footer ? <div className="stat-foot">{footer}</div> : null}
    </div>
  )
}

export function Badge({ tone = 'neutral', children, dot }: { tone?: Tone; children: ReactNode; dot?: boolean }) {
  return (
    <span className={`badge tone-${tone}`}>
      {dot ? <span className="badge-dot" aria-hidden="true" /> : null}
      {children}
    </span>
  )
}

const tones: Record<string, Tone> = {
  approved: 'success',
  active: 'success',
  ready: 'success',
  succeeded: 'success',
  done: 'success',
  sent: 'success',
  delivered: 'success',
  resolved: 'success',
  closed: 'success',
  accepted: 'success',
  implemented: 'success',
  confirmed: 'success',
  matches: 'success',
  pending: 'warning',
  draft: 'neutral',
  proposed: 'info',
  awaiting_owner: 'warning',
  acknowledged: 'info',
  in_progress: 'info',
  running: 'info',
  open: 'warning',
  warning: 'warning',
  exception: 'neutral',
  rejected: 'danger',
  failed: 'danger',
  dead: 'danger',
  locked: 'danger',
  critical: 'danger',
  contradicted: 'danger',
  rolled_back: 'danger',
  inspecting: 'info',
  prechecking: 'info',
  starting: 'info',
  blocked: 'warning',
  timed_out: 'danger',
  unknown: 'danger',
  dismissed: 'neutral',
  cancelled: 'neutral',
  superseded: 'neutral',
  info: 'info',
  ok: 'success',
  passed: 'success',
  pass: 'success',
  published: 'success',
  reconciled: 'success',
  cross_checked: 'info',
  collected: 'info',
  no_data: 'neutral',
  not_connected: 'neutral',
  not_reconciled: 'neutral',
  unsupported: 'neutral',
  shadowed: 'neutral',
  stale: 'warning',
  partial: 'warning',
  warn: 'warning',
  conflict: 'warning',
  overlap_conflict: 'warning',
  not_configured: 'warning',
  unavailable: 'warning',
  mismatch: 'danger',
  fail: 'danger',
  schema_unsupported: 'danger',
  policy_blocked: 'danger',
  permission_denied: 'danger',
}

export function toneOf(status: string): Tone {
  return tones[status] ?? 'neutral'
}

// statusLabel translates a status code when the catalogue knows it and falls
// back to the code itself.
export function statusLabel(t: T, status: string): string {
  const key = `st_${status}`
  return isMessageKey(key) ? t(key) : status.replaceAll('_', ' ')
}

export function StatusBadge({ t, status }: { t: T; status: string }) {
  return (
    <Badge tone={toneOf(status)} dot>
      {statusLabel(t, status)}
    </Badge>
  )
}

type FieldChild = ReactElement<{ id?: string; 'aria-describedby'?: string }>

// Field renders a visible label linked to its control.
export function Field({ label, hint, children, grow }: { label: string; hint?: string; children: FieldChild; grow?: boolean }) {
  const id = useId()
  const hintId = `${id}-hint`
  return (
    <div className={grow ? 'field grow' : 'field'}>
      <label htmlFor={id}>{label}</label>
      {cloneElement(children, hint ? { id, 'aria-describedby': hintId } : { id })}
      {hint ? (
        <span className="field-hint" id={hintId}>
          {hint}
        </span>
      ) : null}
    </div>
  )
}

export function MonthStepper({ t, label, value, onChange }: { t: T; label: string; value: string; onChange: (month: string) => void }) {
  const id = useId()
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      <div className="stepper">
        <button type="button" className="icon-btn" aria-label={t('monthPrev')} onClick={() => onChange(addMonths(value, -1))}>
          <Icon name="chevronLeft" />
        </button>
        <input id={id} type="month" value={value} onChange={(e) => e.target.value && onChange(e.target.value)} />
        <button type="button" className="icon-btn" aria-label={t('monthNext')} onClick={() => onChange(addMonths(value, 1))}>
          <Icon name="chevronRight" />
        </button>
      </div>
    </div>
  )
}

export function Segmented<V extends string>({
  label,
  options,
  value,
  onChange,
}: {
  label: string
  options: readonly { value: V; label: string; ariaLabel?: string }[]
  value: V
  onChange: (value: V) => void
}) {
  return (
    <div className="segmented" role="group" aria-label={label}>
      {options.map((o) => (
        <button key={o.value} type="button" aria-pressed={o.value === value} aria-label={o.ariaLabel} onClick={() => onChange(o.value)}>
          {o.label}
        </button>
      ))}
    </div>
  )
}

export function Switch({
  label,
  checked,
  onChange,
  disabled,
}: {
  label: string
  checked: boolean
  onChange: (checked: boolean) => void
  disabled?: boolean
}) {
  return (
    <label className="switch">
      <input type="checkbox" role="switch" checked={checked} disabled={disabled} onChange={(e) => onChange(e.target.checked)} />
      <span className="switch-track" aria-hidden="true">
        <span className="switch-thumb" />
      </span>
      <span>{label}</span>
    </label>
  )
}

export type TabItem<V extends string> = { id: V; label: string; count?: number; icon?: IconName }

// Tabs follows the WAI-ARIA tabs pattern; panels are rendered by the caller
// with TabPanel and the same prefix.
export function Tabs<V extends string>({
  prefix,
  label,
  tabs,
  value,
  onChange,
}: {
  prefix: string
  label: string
  tabs: readonly TabItem<V>[]
  value: V
  onChange: (value: V) => void
}) {
  const onKey = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft' && e.key !== 'Home' && e.key !== 'End') return
    e.preventDefault()
    const i = tabs.findIndex((x) => x.id === value)
    const next = e.key === 'Home' ? 0 : e.key === 'End' ? tabs.length - 1 : (i + (e.key === 'ArrowRight' ? 1 : -1) + tabs.length) % tabs.length
    const tab = tabs[next]
    if (!tab) return
    onChange(tab.id)
    document.getElementById(`${prefix}-tab-${tab.id}`)?.focus()
  }
  return (
    <div className="tabs" role="tablist" aria-label={label} onKeyDown={onKey}>
      {tabs.map((tab) => (
        <button
          key={tab.id}
          id={`${prefix}-tab-${tab.id}`}
          type="button"
          role="tab"
          aria-selected={tab.id === value}
          aria-controls={`${prefix}-panel-${tab.id}`}
          tabIndex={tab.id === value ? 0 : -1}
          onClick={() => onChange(tab.id)}
        >
          {tab.icon ? <Icon name={tab.icon} size={16} /> : null}
          {tab.label}
          {tab.count ? <span className="tab-count">{tab.count}</span> : null}
        </button>
      ))}
    </div>
  )
}

export function TabPanel({ prefix, id, active, children }: { prefix: string; id: string; active: boolean; children: ReactNode }) {
  return (
    <div role="tabpanel" id={`${prefix}-panel-${id}`} aria-labelledby={`${prefix}-tab-${id}`} hidden={!active} className="tab-panel">
      {children}
    </div>
  )
}

export function EmptyState({ icon = 'sparkle', title, children, action }: { icon?: IconName; title: string; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className="empty">
      <span className="empty-icon">
        <Icon name={icon} size={22} />
      </span>
      <p className="empty-title">{title}</p>
      {children ? <p className="empty-hint">{children}</p> : null}
      {action}
    </div>
  )
}

export function Notice({ tone = 'info', role, children }: { tone?: Tone; role?: 'status' | 'alert'; children: ReactNode }) {
  const icon: IconName = tone === 'danger' ? 'alert' : tone === 'success' ? 'check' : tone === 'warning' ? 'alert' : 'info'
  return (
    <div className={`notice tone-${tone}`} role={role}>
      <Icon name={icon} />
      <div className="notice-body">{children}</div>
    </div>
  )
}

export function Loading({ label }: { label: string }) {
  return (
    <div className="loading">
      <span className="spinner" aria-hidden="true" />
      <span>{label}</span>
    </div>
  )
}

// ShareBar draws a horizontal bar for a percentage between 0 and 100.
export function ShareBar({ percent, tone = 'accent' }: { percent: number; tone?: Tone }) {
  const width = Math.max(0, Math.min(100, percent))
  return (
    <svg className={`share tone-${tone}`} viewBox="0 0 100 6" preserveAspectRatio="none" aria-hidden="true" focusable="false">
      <rect className="share-track" x="0" y="0" width="100" height="6" rx="3" />
      {width > 0 ? <rect className="share-fill" x="0" y="0" width={Math.max(width, 1.5)} height="6" rx="3" /> : null}
    </svg>
  )
}

export type MenuEntry =
  | { kind?: 'item'; label: string; onSelect: () => void; icon?: IconName; danger?: boolean; checked?: boolean }
  | { kind: 'separator' }
  | { kind: 'header'; content: ReactNode }

// Menu is a button that opens a list of actions (WAI-ARIA menu button).
export function Menu({
  label,
  trigger,
  items,
  className,
  align = 'end',
}: {
  label: string
  trigger: ReactNode
  items: readonly MenuEntry[]
  className?: string
  align?: 'start' | 'end'
}) {
  const [open, setOpen] = useState(false)
  const root = useRef<HTMLDivElement>(null)
  const menuId = useId()

  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      if (root.current && !root.current.contains(e.target as Node)) setOpen(false)
    }
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.key === 'Escape') {
        setOpen(false)
        root.current?.querySelector<HTMLButtonElement>('.menu-trigger')?.focus()
      }
    }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    root.current?.querySelector<HTMLElement>('[role^="menuitem"]')?.focus()
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [open])

  const onMenuKey = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return
    e.preventDefault()
    const list = Array.from(root.current?.querySelectorAll<HTMLElement>('[role^="menuitem"]') ?? [])
    const i = list.indexOf(document.activeElement as HTMLElement)
    list[(i + (e.key === 'ArrowDown' ? 1 : -1) + list.length) % list.length]?.focus()
  }

  return (
    <div className="menu" ref={root}>
      <button
        type="button"
        className={className ? `menu-trigger ${className}` : 'menu-trigger'}
        aria-label={label}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        onClick={() => setOpen(!open)}
      >
        {trigger}
      </button>
      {open ? (
        <div className={`menu-list align-${align}`} role="menu" id={menuId} aria-label={label} onKeyDown={onMenuKey}>
          {items.map((item, i) => {
            if (item.kind === 'separator') return <div key={i} className="menu-separator" role="separator" />
            if (item.kind === 'header')
              return (
                <div key={i} className="menu-header">
                  {item.content}
                </div>
              )
            return (
              <button
                key={i}
                type="button"
                role={item.checked === undefined ? 'menuitem' : 'menuitemradio'}
                aria-checked={item.checked}
                className={item.danger ? 'menu-item danger' : 'menu-item'}
                onClick={() => {
                  setOpen(false)
                  item.onSelect()
                }}
              >
                {item.icon ? <Icon name={item.icon} size={16} /> : <span className="menu-gap" />}
                <span>{item.label}</span>
                {item.checked ? <Icon name="check" size={16} /> : null}
              </button>
            )
          })}
        </div>
      ) : null}
    </div>
  )
}
