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

// chartValue converts an amount for drawing only; never use it for arithmetic
// whose result is shown as money.
export function chartValue(value: string): number {
  return Number(roundDecimal(value, 2))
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