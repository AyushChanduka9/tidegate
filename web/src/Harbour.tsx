// The barrier recedes to the left. Everything on it is placed by its scale s,
// so that all edges meet in one vanishing point.
const at = (s: number) => ({ x: -165 + 858 * s, base: 380 + 100 * s, top: 380 + 25 * s })
const piers = [0.25, 0.42, 0.7, 1.15, 1.8]

function Gate({ from, to, name = '' }: { from: number; to: number; name?: string }) {
  const [a, b] = [at(from), at(to)]
  const ribs = [0.2, 0.4, 0.6, 0.8].map((t) => at(from + (to - from) * t))
  return (
    <g className={`gate ${name}`}>
      <path d={`M${a.x} ${a.top}L${b.x} ${b.top}V${b.base + 40}L${a.x} ${a.base + 40}z`} fill="url(#gate)" />
      <path d={`M${a.x} ${a.top}L${b.x} ${b.top}v${9 * to}L${a.x} ${a.top + 9 * from}z`} fill="#ffc0a6" />
      <path d={ribs.map((r) => `M${r.x} ${r.top + 6}V${r.base + 40}`).join('')} stroke="#98300f" strokeWidth={5 * to} />
    </g>
  )
}

/** A tide barrier at dusk. Its gates open one at a time, like the waves of a rollout. */
export function Harbour() {
  const [near, far] = [at(2.1), at(0.15)]
  return (
    <svg className="harbour" viewBox="0 0 1440 640" preserveAspectRatio="xMaxYMax slice" role="img" aria-label="A tide barrier with steel-roofed piers, receding into the distance. Its gates open one after another.">
      <defs>
        <linearGradient id="sky" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#0d4650" />
          <stop offset="1" stopColor="#6fb0a6" />
        </linearGradient>
        <linearGradient id="sea" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#1d6f74" />
          <stop offset="1" stopColor="#0a363f" />
        </linearGradient>
        <linearGradient id="steel" x1="0" y1="0" x2="1" y2="0">
          <stop offset="0" stopColor="#f4faf8" />
          <stop offset="0.45" stopColor="#c3d8d6" />
          <stop offset="1" stopColor="#6d9496" />
        </linearGradient>
        <linearGradient id="gate" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#ff7d52" />
          <stop offset="1" stopColor="#c9401c" />
        </linearGradient>
      </defs>
      <rect width="1440" height="400" fill="url(#sky)" />
      <circle cx="1090" cy="290" r="78" fill="#ffd9c2" />
      <path d="M0 384v-26h60v-22h40v14h70v-34h30v44h90v-18h56v20h110v-30h28v30h140v-16h70v-26h26v40h150v-22h52v-18h38v40h140v-26h46v-20h30v48h170v-30h94v58z" fill="#3f8d8b" />
      <rect y="380" width="1440" height="180" fill="#8fcdc3" />
      <path d="M0 392h1440M120 402h1320M420 414h1020M760 428h680" stroke="#c4e8e0" strokeWidth="2.5" strokeDasharray="90 60 30 110" />
      <Gate from={0.15} to={0.25} />
      {piers.slice(0, -1).map((s, i) => (
        <Gate key={s} from={s} to={piers[i + 1]!} name={`g${i}`} />
      ))}
      <Gate from={1.8} to={2.1} />
      {piers.map((s) => (
        <g key={s} transform={`translate(${at(s).x} ${at(s).base}) scale(${s})`}>
          <path d="M-42-130h84l14 170h-112z" fill="#e2ece9" />
          <path d="M6-130h36l14 170h-46z" fill="#9dbab8" />
          <path d="M-56-126c0-104 30-160 62-172 36 20 54 84 54 172z" fill="url(#steel)" />
          <path d="M6-298c-10 50-14 108-14 172M-26-234c-8 34-12 70-12 108M34-240c4 34 6 72 6 114" fill="none" stroke="#54807f" strokeWidth="3" />
          <rect x="-62" y="-130" width="128" height="12" rx="3" fill="#28616a" />
          <circle cx="4" cy="-96" r="7" fill="#ff7d52" />
        </g>
      ))}
      <path d={`M0 ${far.base}L${far.x} ${far.base}L${near.x} ${near.base}V640H0z`} fill="url(#sea)" />
      <g className="swell" fill="none" stroke="#4b9c9b" strokeLinecap="round">
        <path d="M-120 452q30-12 60 0t60 0M180 486q34-14 68 0t68 0 68 0M640 540q40-16 80 0t80 0M420 512q30-10 60 0t60 0" strokeWidth="4" />
        <path d="M-60 560q46-18 92 0t92 0 92 0M520 598q50-20 100 0t100 0 100 0M980 590q50-20 100 0t100 0M300 622q50-20 100 0t100 0M1260 622q50-20 100 0t100 0" strokeWidth="6" />
      </g>
    </svg>
  )
}

export function Mark({ size = 26 }: { size?: number }) {
  return <img src={`${import.meta.env.BASE_URL}icon.svg`} alt="" width={size} height={size} />
}
