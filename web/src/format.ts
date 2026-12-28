import type { Locale } from './i18n'

const decimalPattern = /^-?\d+(\.\d+)?$/

// roundDecimal rounds a decimal string half away from zero to `digits`
// fractional digits using string arithmetic only, so amounts are never turned
// into binary floats (ADR-0011).
export function roundDecimal(value: string, digits: number): string {
  if (!decimalPattern.test(value)) {
    throw new Error(`not a decimal: ${value}`)
  }
  const negative = value.startsWith('-')
  const [intPart = '0', frac = ''] = (negative ? value.slice(1) : value).split('.')
  const padded = (frac + '0'.repeat(digits + 1)).slice(0, digits + 1)
  let scaled = BigInt(intPart + padded.slice(0, digits))
  if (Number(padded.charAt(digits)) >= 5) {
    scaled += 1n
  }
  const s = scaled.toString().padStart(digits + 1, '0')
  const whole = s.slice(0, s.length - digits)
  const fraction = digits > 0 ? '.' + s.slice(s.length - digits) : ''
  const zero = /^0+$/.test(whole + fraction.slice(1))
  return (negative && !zero ? '-' : '') + whole + fraction
}

const tags: Record<Locale, string> = { vi: 'vi-VN', en: 'en-US' }

// formatMoney formats a decimal string as currency. Intl.NumberFormat accepts
// numeric strings as exact decimals, so no precision is lost.
export function formatMoney(value: string, currency: string, locale: Locale): string {
  const rounded = roundDecimal(value, 2)
  const fmt = new Intl.NumberFormat(tags[locale], { style: 'currency', currency, minimumFractionDigits: 2, maximumFractionDigits: 2 })
  return fmt.format(rounded as `${number}`)
}

// changeRatio returns (current - previous) / previous as a percentage string
// with one decimal, or null when previous is zero.
export function changePercent(current: string, previous: string): string | null {
  const scale = 10n ** 12n
  const toScaled = (v: string) => BigInt(roundDecimal(v, 12).replace('.', ''))
  const prev = toScaled(previous)
  if (prev === 0n) {
    return null
  }
  const diff = toScaled(current) - prev
  const ratio = (diff * 1000n * scale) / (prev < 0n ? -prev : prev) // tenths of a percent, scaled
  const tenths = ratio / scale
  const sign = tenths < 0n ? '-' : '+'
  const abs = tenths < 0n ? -tenths : tenths
  return `${sign}${abs / 10n}.${abs % 10n}%`
}

// divideDecimal divides a decimal string by a positive whole number and rounds
// half away from zero to `digits` fractional digits, with BigInt only.
export function divideDecimal(value: string, divisor: number, digits: number): string {
  if (!Number.isInteger(divisor) || divisor <= 0) {
    throw new Error(`not a positive whole number: ${divisor}`)
  }
  const extra = 12
  const scaled = BigInt(roundDecimal(value, digits + extra).replace('.', ''))
  const negative = scaled < 0n
  const quotient = (negative ? -scaled : scaled) / BigInt(divisor)
  const s = quotient.toString().padStart(digits + extra + 1, '0')
  const text = `${s.slice(0, s.length - digits - extra)}.${s.slice(s.length - digits - extra)}`
  return roundDecimal((negative ? '-' : '') + text, digits)
}

// chartValue converts an amount for drawing only; never use it for arithmetic
// whose result is shown as money.
export function chartValue(value: string): number {
  return Number(roundDecimal(value, 2))
}

// sharePercent returns part / total as a percentage between 0 and 100 for
// drawing bars. It is never shown as a number.
export function sharePercent(part: string, total: string): number {
  const t = chartValue(total)
  if (t <= 0) return 0
  return Math.min(100, Math.max(0, (chartValue(part) / t) * 100))
}

export function monthOf(date: Date): string {
  return date.toISOString().slice(0, 7)
}

export function addMonths(month: string, n: number): string {
  const [y, m] = month.split('-').map(Number) as [number, number]
  const d = new Date(Date.UTC(y, m - 1 + n, 1))
  return monthOf(d)
}

// percentOf turns a ratio such as "0.0049" into a percentage string such as
// "0.490" by moving the decimal point, without floating point.
export function percentOf(ratio: string, digits: number): string {
  const negative = ratio.startsWith('-')
  const [i = '0', f = ''] = (negative ? ratio.slice(1) : ratio).split('.')
  const padded = f.padEnd(2, '0')
  const shifted = `${(i + padded.slice(0, 2)).replace(/^0+(?=\d)/, '')}.${padded.slice(2) || '0'}`
  return roundDecimal((negative ? '-' : '') + shifted, digits)
}

// sumDecimals adds decimal strings exactly with BigInt at 10 fractional digits,
// the scale of the mart.
export function sumDecimals(values: readonly string[]): string {
  const scale = 10
  let total = 0n
  for (const v of values) {
    const negative = v.startsWith('-')
    const [i = '0', f = ''] = (negative ? v.slice(1) : v).split('.')
    const n = BigInt(i + (f + '0'.repeat(scale)).slice(0, scale))
    total += negative ? -n : n
  }
  const negative = total < 0n
  const s = (negative ? -total : total).toString().padStart(scale + 1, '0')
  return `${negative ? '-' : ''}${s.slice(0, -scale)}.${s.slice(-scale)}`
}

// initials returns up to two letters for an avatar.
export function initials(name: string): string {
  const base = name.split('@')[0] ?? name
  const parts = base.split(/[\s._-]+/).filter(Boolean)
  const letters = parts.length >= 2 ? (parts[0]?.charAt(0) ?? '') + (parts[1]?.charAt(0) ?? '') : base.slice(0, 2)
  return letters.toUpperCase() || '?'
}

// shortDateTime formats an RFC 3339 timestamp for tables.
export function shortDateTime(value: string | undefined, locale: Locale): string {
  if (!value) return '—'
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return value
  return new Intl.DateTimeFormat(tags[locale], { dateStyle: 'medium', timeStyle: 'short' }).format(d)
}