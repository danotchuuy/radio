// Two small single-series charts. Built by hand: values are always printed beside the marks,
// a table of the same data sits next to each chart, and nothing depends on colour alone.
import type { ReactNode } from 'react'

export type BarDatum = { key: string; label: ReactNode; title: string; value: number; valueLabel: string; note?: string }

/** Horizontal bars for comparing amounts across named things (artists). Sorted by the caller. */
export function BarList({ label, data }: { label: string; data: BarDatum[] }) {
  const max = Math.max(...data.map((d) => d.value), 0)
  return (
    <ul className="viz bars" aria-label={label}>
      {data.map((d) => (
        <li key={d.key} className="bar-row" title={`${d.title}: ${d.valueLabel}${d.note ? ` (${d.note})` : ''}`}>
          <span className="bar-label">{d.label}</span>
          <span className="bar-track">
            {/* The fill takes its share of the space left after the printed value. */}
            <span className="bar-fill" style={{ width: `calc((100% - 150px) * ${max > 0 ? d.value / max : 0})` }} aria-hidden="true" />
            <span className="bar-value">
              {d.valueLabel} {d.note ? <small>{d.note}</small> : null}
            </span>
          </span>
        </li>
      ))}
    </ul>
  )
}

export type ColumnDatum = { key: string; axisLabel: string; title: string; value: number; valueLabel: string; note?: string }

/** Pixels the tallest column gets; the chart is 200px high, which leaves room for the value above it. */
const PLOT_HEIGHT = 160

/** Columns for one measure over months, oldest first. */
export function ColumnChart({ label, data }: { label: string; data: ColumnDatum[] }) {
  const max = Math.max(...data.map((d) => d.value), 0)
  // With many months, print only the highest value and leave the rest to hover, focus and the table.
  const dense = data.length > 8
  const topKey = data.reduce<ColumnDatum | undefined>((best, d) => (!best || d.value > best.value ? d : best), undefined)?.key
  return (
    <div className="viz" role="group" aria-label={label}>
      <ol className="columns">
        {data.map((d) => (
          <li key={d.key} className="column" tabIndex={0} aria-label={`${d.title}: ${d.valueLabel}${d.note ? `, ${d.note}` : ''}`}>
            <span className="viz-tip" aria-hidden="true">
              {d.title}: {d.valueLabel}
              {d.note ? ` · ${d.note}` : ''}
            </span>
            <span className="column-stack" aria-hidden="true">
              {!dense || d.key === topKey ? <span className="column-value">{d.valueLabel}</span> : null}
              <span className="column-bar" style={{ height: max > 0 ? Math.round((d.value / max) * PLOT_HEIGHT) : 0 }} />
            </span>
          </li>
        ))}
      </ol>
      <ol className="column-axis" aria-hidden="true">
        {data.map((d) => (
          <li key={d.key}>{d.axisLabel}</li>
        ))}
      </ol>
    </div>
  )
}

export function Stat({ label, value, note }: { label: string; value: string; note?: string }) {
  return (
    <div className="stat">
      <div className="stat-label">{label}</div>
      <div className="stat-value">{value}</div>
      {note ? <div className="stat-note">{note}</div> : null}
    </div>
  )
}
