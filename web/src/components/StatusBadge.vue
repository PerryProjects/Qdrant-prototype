<script lang="ts">
import type { ImageStatus } from '../api'

export type BadgeKind = 'busy' | 'pending' | 'indexed' | 'failed'

export const imageStatus: Record<ImageStatus, [BadgeKind, string]> = {
  pending: ['pending', 'Wartet'],
  indexed: ['indexed', 'Indexiert'],
  failed: ['failed', 'Fehlgeschlagen'],
}
</script>

<script setup lang="ts">
defineProps<{ kind: BadgeKind; label: string }>()

// Icon and text differ per state, so the colour is never the only signal.
const look: Record<BadgeKind, [string, string]> = {
  busy: ['pi pi-spin pi-spinner', 'bg-primary-50 text-primary-700 ring-primary-200 dark:bg-primary-400/10 dark:text-primary-300 dark:ring-primary-400/25'],
  pending: ['pi pi-clock', 'bg-amber-50 text-amber-800 ring-amber-200 dark:bg-amber-400/10 dark:text-amber-300 dark:ring-amber-400/25'],
  indexed: ['pi pi-check', 'bg-emerald-50 text-emerald-800 ring-emerald-200 dark:bg-emerald-400/10 dark:text-emerald-300 dark:ring-emerald-400/25'],
  failed: ['pi pi-times', 'bg-red-50 text-red-700 ring-red-200 dark:bg-red-400/10 dark:text-red-300 dark:ring-red-400/25'],
}
</script>

<template>
  <span
    class="inline-flex items-center gap-1.5 whitespace-nowrap rounded-full px-2.5 py-1 text-xs font-medium ring-1 ring-inset"
    :class="look[kind][1]"
  >
    <i :class="look[kind][0]" class="text-[0.7rem]" aria-hidden="true" />
    {{ label }}
  </span>
</template>
