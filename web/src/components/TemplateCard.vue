<script setup lang="ts">
import { ref, watch } from 'vue'
import { m } from 'motion-v'
import { getTemplate, type Template } from '../api'
import BoardButtons from './BoardButtons.vue'

const props = withDefaults(defineProps<{ t: Template & { variants?: number }; index?: number; compact?: boolean; actions?: boolean }>(), {
  index: 0,
  compact: false,
  actions: true,
})
defineEmits<{ open: [] }>()

// Presigned screenshot URLs expire after ~15 minutes: on an error, fetch the template once for a fresh URL.
const url = ref(props.t.screenshot_url)
const loaded = ref(false)
const broken = ref(false)
let renewed = false
watch(
  () => props.t,
  (t) => {
    url.value = t.screenshot_url
    loaded.value = broken.value = renewed = false
  },
)

async function onError() {
  if (renewed) return void (broken.value = true)
  renewed = true
  try {
    const fresh = await getTemplate(props.t.id)
    if (fresh.screenshot_url && fresh.screenshot_url !== url.value) url.value = fresh.screenshot_url
    else broken.value = true
  } catch {
    broken.value = true
  }
}
</script>

<template>
  <m.div
    class="card group relative h-full w-full overflow-hidden transition-shadow hover:shadow-lg"
    :initial="{ opacity: 0, y: 14 }"
    :animate="{ opacity: 1, y: 0 }"
    :transition="{ delay: Math.min(index, 12) * 0.03 }"
  >
    <button
      type="button"
      class="flex h-full w-full flex-col text-left"
      :aria-label="`Vorlage „${t.subject}“ von ${t.company} öffnen`"
      @click="$emit('open')"
    >
      <div class="relative aspect-[4/3] w-full overflow-hidden bg-surface-100 dark:bg-surface-800">
        <img
          v-if="url && !broken"
          :src="url"
          alt=""
          loading="lazy"
          class="img-fade size-full object-cover object-top transition-transform duration-500 group-hover:scale-[1.02]"
          :class="{ 'is-loaded': loaded }"
          @load="loaded = true"
          @error="onError"
        />
        <span v-else class="muted grid size-full place-items-center text-sm">
          <span><i class="pi pi-image mr-2" aria-hidden="true" />Kein Screenshot</span>
        </span>
        <slot name="badge" />
      </div>
      <div class="flex w-full flex-1 flex-col gap-1.5" :class="compact ? 'p-3' : 'p-4'">
        <p class="muted truncate text-xs font-medium uppercase tracking-wide">{{ t.company || 'Unbekannter Absender' }}</p>
        <p class="line-clamp-2 font-semibold leading-snug" :class="{ 'text-sm': compact }">{{ t.subject || '(ohne Betreff)' }}</p>
        <p v-if="t.preheader && !compact" class="muted line-clamp-2 text-sm">{{ t.preheader }}</p>
        <slot />
        <p v-if="t.variants" class="muted text-xs">
          <i class="pi pi-clone mr-1 text-[0.7rem]" aria-hidden="true" />+ {{ t.variants }} fast gleiche {{ t.variants === 1 ? 'Variante' : 'Varianten' }} ausgeblendet
        </p>
        <div v-if="t.categories.length && !compact" class="mt-auto flex flex-wrap gap-1.5 pt-2">
          <span
            v-for="c in t.categories.slice(0, 3)"
            :key="c"
            class="rounded-full bg-surface-100 px-2.5 py-0.5 text-xs text-surface-700 dark:bg-surface-800 dark:text-surface-300"
          >
            {{ c }}
          </span>
        </div>
      </div>
    </button>
    <BoardButtons v-if="actions" kind="template" :id="t.id" overlay class="absolute right-2 top-2" />
  </m.div>
</template>
