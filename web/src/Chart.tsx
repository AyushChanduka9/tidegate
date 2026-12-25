import { useId, useState } from 'react'

export type Point = { t: number; canary: number; control: number; failing: boolean }

const W = 340
const H = 150
const M = { top: 10, right: 12, bottom: 22, left: 44 }

/** Canary against control for one check in one stratum. One axis, two lines. */
export function Chart({ points, unit, against }: { points: Point[]; unit: 'percent' | 'ms'; against: string }) {
  const [hover, setHover] = useState<number>()
  const title = useId()
  const show = (v: number) => (unit === 'percent' ? `${(v * 100).toFixed(v > 0 && v < 0.1 ? 2 : 0)}%` : `${(v * 1000).toFixed(1)} ms`)
  const t0 = points[0]?.t ?? 0
  const span = Math.max((points.at(-1)?.t ?? 0) - t0, 1)
  const top = niceMax(Math.max(...points.flatMap((p) => [p.canary, p.control]), unit === 'percent' ? 0.01 : 0.005))
  const x = (t: number) => M.left + ((t - t0) / span) * (W - M.left - M.right)
  const y = (v: number) => H - M.bottom - (v / top) * (H - M.top - M.bottom)
  const line = (pick: (p: Point) => number) => points.map((p, i) => `${i ? 'L' : 'M'}${x(p.t).toFixed(1)},${y(pick(p)).toFixed(1)}`).join('')
  const at = hover === undefined ? undefined : points[hover]

  const move = (e: React.PointerEvent<SVGSVGElement>) => {
    const box = e.currentTarget.getBoundingClientRect()
    const px = ((e.clientX - box.left) / box.width) * W
    let best = 0
    points.forEach((p, i) => {
      if (Math.abs(x(p.t) - px) < Math.abs(x(points[best]!.t) - px)) best = i
    })
    setHover(best)
  }

  return (
    <div className="chart">
      <svg viewBox={`0 0 ${W} ${H}`} role="img" aria-labelledby={title} onPointerMove={move} onPointerLeave={() => setHover(undefined)}>
        <title id={title}>{`Canary compared with ${against}, highest value ${show(top)}`}</title>
        {[0, top / 2, top].map((v) => (
          <g key={v}>
            <line className="rule" x1={M.left} x2={W - M.right} y1={y(v)} y2={y(v)} />
            <text className="tick" x={M.left - 6} y={y(v) + 3} textAnchor="end">
              {show(v)}
            </text>
          </g>
        ))}
        <text className="tick" x={M.left} y={H - 6}>
          0s
        </text>
        <text className="tick" x={W - M.right} y={H - 6} textAnchor="end">
          {Math.round(span / 1000)}s
        </text>
        {at && <line className="cross" x1={x(at.t)} x2={x(at.t)} y1={M.top} y2={H - M.bottom} />}
        <path className="line control" d={line((p) => p.control)} />
        <path className="line canary" d={line((p) => p.canary)} />
        {points.map((p, i) => (p.failing || points.length === 1 || i === hover) && <circle key={i} className="dot canary" cx={x(p.t)} cy={y(p.canary)} r="4" />)}
        {points.map((p, i) => (points.length === 1 || i === hover) && <circle key={i} className="dot control" cx={x(p.t)} cy={y(p.control)} r="4" />)}
      </svg>
      <p className="readout" aria-live="off">
        {at ? (
          <>
            After {Math.round((at.t - t0) / 1000)}s: canary {show(at.canary)}, {against} {show(at.control)}
            {at.failing ? ', failing' : ''}
          </>
        ) : (
          <>
            Latest: canary {show(points.at(-1)?.canary ?? 0)}, {against} {show(points.at(-1)?.control ?? 0)}
          </>
        )}
      </p>
    </div>
  )
}

function niceMax(v: number) {
  const p = 10 ** Math.floor(Math.log10(v))
  return ([1, 2, 5, 10].find((m) => m * p >= v) ?? 10) * p
}
