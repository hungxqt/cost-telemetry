import { describe, expect, it } from 'vitest'

import { addMonths, changePercent, divideDecimal, formatMoney, percentOf, roundDecimal, sharePercent, sumDecimals } from './format'

describe('decimal helpers', () => {
  it('rounds half away from zero without floats', () => {
    expect(roundDecimal('1.005', 2)).toBe('1.01')
    expect(roundDecimal('-1.005', 2)).toBe('-1.01')
    expect(roundDecimal('0.999', 2)).toBe('1.00')
    expect(roundDecimal('-0.001', 2)).toBe('0.00')
    expect(roundDecimal('12345678901234567890.123456789', 2)).toBe('12345678901234567890.12')
    expect(() => roundDecimal('1e5', 2)).toThrow()
  })

  it('formats money per locale', () => {
    expect(formatMoney('1234.5650000001', 'USD', 'en')).toBe('$1,234.57')
    expect(formatMoney('-0.1', 'USD', 'en')).toBe('-$0.10')
  })

  it('computes changes and percentages', () => {
    expect(changePercent('110', '100')).toBe('+10.0%')
    expect(changePercent('90', '100')).toBe('-10.0%')
    expect(changePercent('1', '0')).toBeNull()
    expect(percentOf('0.0049', 3)).toBe('0.490')
    expect(percentOf('0.123456', 2)).toBe('12.35')
    expect(percentOf('1', 1)).toBe('100.0')
  })

  it('sums decimals exactly', () => {
    expect(sumDecimals(['0.1', '0.2'])).toBe('0.3000000000')
    expect(sumDecimals(['-5', '2.5'])).toBe('-2.5000000000')
    expect(sumDecimals([])).toBe('0.0000000000')
  })

  it('divides decimals exactly', () => {
    expect(divideDecimal('10', 3, 2)).toBe('3.33')
    expect(divideDecimal('20', 3, 2)).toBe('6.67')
    expect(divideDecimal('0.05', 2, 2)).toBe('0.03')
    expect(divideDecimal('-0.05', 2, 2)).toBe('-0.03')
    expect(divideDecimal('387661.6100000001', 25, 2)).toBe('15506.46')
    expect(() => divideDecimal('1', 0, 2)).toThrow()
  })

  it('computes shares for drawing only', () => {
    expect(sharePercent('25', '100')).toBe(25)
    expect(sharePercent('-5', '100')).toBe(0)
    expect(sharePercent('150', '100')).toBe(100)
    expect(sharePercent('1', '0')).toBe(0)
  })

  it('moves across months', () => {
    expect(addMonths('2026-01', -1)).toBe('2025-12')
    expect(addMonths('2026-12', 1)).toBe('2027-01')
  })
})
