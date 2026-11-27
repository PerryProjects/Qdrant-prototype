<script setup lang="ts">
export type BadgeKind = 'busy' | 'pending' | 'indexed' | 'failed'

defineProps<{ kind: BadgeKind; label: string }>()

// Icon and text differ per state, so the color is never the only signal.
const icons: Record<BadgeKind, string> = { busy: '↑', pending: '◷', indexed: '✓', failed: '✕' }
</script>

<template>
  <span class="badge" :class="`badge-${kind}`">
    <span aria-hidden="true">{{ icons[kind] }}</span> {{ label }}
  </span>
</template>
