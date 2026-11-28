<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import { animate, useReducedMotion } from 'motion-v'

const props = defineProps<{ value: number }>()
const shown = ref(0)
const reduced = useReducedMotion()
let anim: { stop: () => void } | undefined

watch(
  () => props.value,
  (to) => {
    anim?.stop()
    if (reduced.value) return void (shown.value = to)
    anim = animate(shown.value, to, { duration: 0.9, ease: [0.22, 1, 0.36, 1], onUpdate: (v) => (shown.value = Math.round(v)) })
  },
  { immediate: true },
)
onBeforeUnmount(() => anim?.stop())
</script>

<template>
  <span class="tabular-nums">{{ shown.toLocaleString('de-DE') }}</span>
</template>
