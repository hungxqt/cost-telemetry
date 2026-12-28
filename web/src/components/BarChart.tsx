import { useId, useState } from 'react'

import { chartValue } from '../format'

export type Bar = { label: string; value: string; title: string; detail?: string }

const width = 960
const top = 16
const bottom = 26

// BarChart draws one bar per value in SVG with light grid lines and a tooltip
// on hover. Values are decimal strings and are converted to numbers only for
// geometry; the tooltip shows the exact formatted amount from `title`.
export function BarChart({ bars, ariaLabel, height = 220 }: { bars: readonly Bar[]; ariaLabel: string; height?: number }) {
  const gradient = `bar-fill-${useId().replace(/[^a-zA-Z0-9]/g, '')}`
  const [hover, setHover] = useState<number | null>(null)
  const plot = height - top - bottom
  const values = bars.map((b) => chartValue(b.value))
  const maxValue = Math.max(0, ...values)
  const minValue = Math.min(0, ...values)
  const span = maxValue - minValue || 1
  const slot = bars.length > 0 ? width / bars.length : width
  const barWidth = Math.max(2, Math.min(56, slot * 0.62))
  const zeroY = top + (maxValue / span) * plot
  const every = Math.ceil(bars.length / 14)
  const active = hover === null ? undefined : bars[hover]

  return (
    <div className="chart-scroll">
      <svg className="chart" viewBox={`0 0 ${width} ${height}`} role="img" aria-label={ariaLabel} onMouseLeave={() => setHover(null)}>
        <defs>
          <linearGradient id={gradient} x1="0" y1="0" x2="0" y2="1">
            <stop offset="0" className="bar-stop-top" />
            <stop offset="1" className="bar-stop-bottom" />
          </linearGradient>
        </defs>
        {[0.25, 0.5, 0.75, 1].map((f) => (
          <line key={f} className="grid" x1={0} x2={width} y1={top + plot * (1 - f)} y2={top + plot * (1 - f)} />
        ))}
        <line className="axis" x1={0} x2={width} y1={zeroY} y2={zeroY} />
        {bars.map((b, i) => {
          const v = values[i] ?? 0
          const h = (Math.abs(v) / span) * plot
          const y = v >= 0 ? zeroY - h : zeroY
          const x = i * slot + (slot - barWidth) / 2
          const showLabel = i % every === 0
          return (
            <g key={b.label} className={hover === i ? 'bar-group active' : 'bar-group'} onMouseEnter={() => setHover(i)}>
              <rect className="hit" x={i * slot} y={top} width={slot} height={plot} />
              <rect
                className={v < 0 ? 'bar negative' : 'bar'}
                x={x}
                y={y}
                width={barWidth}
                height={Math.max(h, 1)}
                rx={Math.min(6, barWidth / 3)}
                fill={v < 0 ? undefined : `url(#${gradient})`}
              >
                <title>{b.title}</title>
              </rect>
              {showLabel && (
                <text x={i * slot + slot / 2} y={height - 8} textAnchor="middle" className="tick">
                  {b.label}
                </text>
              )}
            </g>
          )
        })}
        {active && hover !== null && <Tooltip bar={active} x={hover * slot + slot / 2} />}
      </svg>
    </div>
  )
}

function Tooltip({ bar, x }: { bar: Bar; x: number }) {
  const lines = [bar.title, bar.detail].filter((l): l is string => Boolean(l))
  const w = Math.max(...lines.map((l) => l.length)) * 7.4 + 24
  const h = 14 + lines.length * 18
  const left = Math.min(Math.max(x - w / 2, 2), width - w - 2)
  return (
    <g className="tooltip" pointerEvents="none">
      <rect x={left} y={2} width={w} height={h} rx={8} />
      {lines.map((l, i) => (
        <text key={i} x={left + 12} y={22 + i * 18} className={i === 0 ? 'tooltip-title' : 'tooltip-detail'}>
          {l}
        </text>
      ))}
    </g>
  )
}
