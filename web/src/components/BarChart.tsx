import { chartValue } from '../format'

export type Bar = { label: string; value: string; title: string }

// BarChart draws one bar per value in SVG. Values are decimal strings and are
// converted to numbers only for geometry.
export function BarChart({ bars, ariaLabel }: { bars: readonly Bar[]; ariaLabel: string }) {
  const width = 720
  const height = 180
  const values = bars.map((b) => chartValue(b.value))
  const maxValue = Math.max(0, ...values)
  const minValue = Math.min(0, ...values)
  const span = maxValue - minValue || 1
  const slot = bars.length > 0 ? width / bars.length : width
  const barWidth = Math.max(1, slot * 0.7)
  const zeroY = (maxValue / span) * height
  return (
    <svg className="chart" viewBox={`0 0 ${width} ${height + 20}`} role="img" aria-label={ariaLabel}>
      <line x1={0} x2={width} y1={zeroY} y2={zeroY} className="axis" />
      {bars.map((b, i) => {
        const v = values[i] ?? 0
        const h = (Math.abs(v) / span) * height
        const y = v >= 0 ? zeroY - h : zeroY
        const showLabel = bars.length <= 12 || i % Math.ceil(bars.length / 12) === 0
        return (
          <g key={b.label}>
            <rect x={i * slot + (slot - barWidth) / 2} y={y} width={barWidth} height={Math.max(h, 0.5)} className={v < 0 ? 'bar negative' : 'bar'}>
              <title>{b.title}</title>
            </rect>
            {showLabel && (
              <text x={i * slot + slot / 2} y={height + 15} textAnchor="middle" className="tick">
                {b.label}
              </text>
            )}
          </g>
        )
      })}
    </svg>
  )
}
