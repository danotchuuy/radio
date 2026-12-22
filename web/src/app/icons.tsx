// Small inline icons for the player. They are hidden from assistive technology: the buttons carry the labels.
const base = { width: 20, height: 20, viewBox: '0 0 24 24', fill: 'currentColor', 'aria-hidden': true, focusable: false } as const
const line = { ...base, fill: 'none', stroke: 'currentColor', strokeWidth: 2, strokeLinecap: 'round', strokeLinejoin: 'round' } as const

export const PlayIcon = () => (
  <svg {...base}><path d="M8 5.14v13.72a1 1 0 0 0 1.52.85l11-6.86a1 1 0 0 0 0-1.7l-11-6.86A1 1 0 0 0 8 5.14Z" /></svg>
)
export const PauseIcon = () => (
  <svg {...base}><rect x="6" y="5" width="4" height="14" rx="1" /><rect x="14" y="5" width="4" height="14" rx="1" /></svg>
)
export const NextIcon = () => (
  <svg {...base}><path d="M5 5.6v12.8a1 1 0 0 0 1.55.83L15 13.5v4.9a1 1 0 0 0 2 0V5.6a1 1 0 0 0-2 0v4.9L6.55 4.77A1 1 0 0 0 5 5.6Z" /></svg>
)
export const PrevIcon = () => (
  <svg {...base}><path d="M19 5.6v12.8a1 1 0 0 1-1.55.83L9 13.5v4.9a1 1 0 0 1-2 0V5.6a1 1 0 0 1 2 0v4.9l8.45-5.73A1 1 0 0 1 19 5.6Z" /></svg>
)
export const VolumeIcon = ({ muted }: { muted: boolean }) => (
  <svg {...line}>
    <path d="M11 5 6 9H3v6h3l5 4V5Z" fill="currentColor" />
    {muted ? <path d="m16 9 5 6m0-6-5 6" /> : <path d="M15.5 8.5a5 5 0 0 1 0 7M18.5 5.5a9 9 0 0 1 0 13" />}
  </svg>
)
export const QueueIcon = () => (
  <svg {...line}><path d="M4 6h16M4 12h10M4 18h10M18 12v6m-3-3h6" /></svg>
)
export const LyricsIcon = () => (
  <svg {...line}><path d="M4 6h11M4 10h11M4 14h6" /><circle cx="15.5" cy="18" r="2" /><path d="M17.5 18V10.5l3-1" /></svg>
)
export const ExpandIcon = () => (
  <svg {...line}><path d="M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5" /></svg>
)
export const CollapseIcon = () => (
  <svg {...line}><path d="M9 4v5H4M15 4v5h5M9 20v-5H4M15 20v-5h5" /></svg>
)
export const CloseIcon = () => (
  <svg {...line}><path d="m6 6 12 12M18 6 6 18" /></svg>
)
export const HeartIcon = ({ filled }: { filled: boolean }) => (
  <svg {...line}><path d="M12 20s-7-4.35-7-10a4 4 0 0 1 7-2.65A4 4 0 0 1 19 10c0 5.65-7 10-7 10Z" fill={filled ? 'currentColor' : 'none'} /></svg>
)
export const PlaylistAddIcon = () => (
  <svg {...line}><path d="M4 6h12M4 11h12M4 16h7M18 14v6m-3-3h6" /></svg>
)
export const UpIcon = () => (
  <svg {...line}><path d="m6 15 6-6 6 6" /></svg>
)
export const DownIcon = () => (
  <svg {...line}><path d="m6 9 6 6 6-6" /></svg>
)
export const ShuffleIcon = () => (
  <svg {...line}><path d="M3 18h2.5a3 3 0 0 0 2.5-1.3l6-8.4A3 3 0 0 1 16.5 6H21M3 6h2.5a3 3 0 0 1 2.5 1.3l1.3 1.8m5.4 5.8 1.3 1.8a3 3 0 0 0 2.5 1.3H21m-3-15 3 3-3 3m0 6 3 3-3 3" /></svg>
)
export const RepeatIcon = () => (
  <svg {...line}><path d="M17 3l3 3-3 3M4 11V9.5A3.5 3.5 0 0 1 7.5 6H20M7 21l-3-3 3-3m13-2v1.5a3.5 3.5 0 0 1-3.5 3.5H4" /></svg>
)
export const ShareIcon = () => (
  <svg {...line}><path d="M12 15V4m0 0L8 8m4-4 4 4" /><path d="M8 11H6a1 1 0 0 0-1 1v7a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1v-7a1 1 0 0 0-1-1h-2" /></svg>
)
/** A station: a point sending out waves. */
export const RadioIcon = () => (
  <svg {...line}><circle cx="12" cy="12" r="2" fill="currentColor" /><path d="M8.5 8.5a5 5 0 0 0 0 7m7 0a5 5 0 0 0 0-7M5.6 5.6a9 9 0 0 0 0 12.8m12.8 0a9 9 0 0 0 0-12.8" /></svg>
)
export const ThumbUpIcon = ({ filled }: { filled: boolean }) => (
  <svg {...line}><path d="M7 11v9H4a1 1 0 0 1-1-1v-7a1 1 0 0 1 1-1h3Zm0 0 4-8a2.5 2.5 0 0 1 2.5 2.5V9h5.2a2 2 0 0 1 2 2.3l-1.2 7A2 2 0 0 1 17.5 20H7" fill={filled ? 'currentColor' : 'none'} /></svg>
)
export const ThumbDownIcon = ({ filled }: { filled: boolean }) => (
  <svg {...line}><path d="M17 13V4h3a1 1 0 0 1 1 1v7a1 1 0 0 1-1 1h-3Zm0 0-4 8a2.5 2.5 0 0 1-2.5-2.5V15H5.3a2 2 0 0 1-2-2.3l1.2-7A2 2 0 0 1 6.5 4H17" fill={filled ? 'currentColor' : 'none'} /></svg>
)
