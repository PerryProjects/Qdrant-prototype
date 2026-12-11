// How to read a similarity of two e-mail templates (a cosine, 1 = the same). The bands come from the library itself
// (README, "E-mail templates"): two random e-mails score 46 % in the median and 60 % at the 99th percentile; from about
// 85 % the pairs are usually the same brand in the same design, from 95 % the same e-mail or a variant of it.
const BANDS = [
  { min: 0.95, label: 'Fast gleich', tone: 'bg-emerald-600 text-white' },
  { min: 0.85, label: 'Sehr ähnlich', tone: 'bg-emerald-100 text-emerald-800 dark:bg-emerald-400/15 dark:text-emerald-300' },
  { min: 0.7, label: 'Ähnlich', tone: 'bg-sky-100 text-sky-800 dark:bg-sky-400/15 dark:text-sky-300' },
  { min: 0.6, label: 'Entfernt ähnlich', tone: 'bg-amber-100 text-amber-800 dark:bg-amber-400/15 dark:text-amber-300' },
  { min: -1, label: 'Kaum ähnlich', tone: 'bg-surface-200 text-surface-700 dark:bg-surface-700 dark:text-surface-200' },
] as const

// Two unrelated e-mails score about this much; shown as a mark on the bars.
export const UNRELATED = 0.46

const percent = new Intl.NumberFormat('de-DE', { style: 'percent', maximumFractionDigits: 0 })

export const pct = (v: number) => percent.format(Math.max(0, v))

export const rating = (v: number) => BANDS.find((b) => v >= b.min) ?? BANDS[BANDS.length - 1]
