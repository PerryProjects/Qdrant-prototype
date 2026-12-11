<script setup lang="ts">
import { computed, reactive } from 'vue'
import { breakpointsTailwind, useBreakpoints } from '@vueuse/core'
import { m } from 'motion-v'
import Skeleton from 'primevue/skeleton'
import { renewUrl, type ImageStatus } from '../api'
import StatusBadge, { imageStatus } from './StatusBadge.vue'
import BoardButtons from './BoardButtons.vue'
import { favorites, isOn } from '../boards'

export interface GridItem {
  id: string
  filename: string
  url: string
  score?: number
  status?: ImageStatus
}

const props = defineProps<{
  items: GridItem[]
  loading?: boolean
  showStatus?: boolean
  relevance?: boolean
  // Shows the star and the board menu on each image (only on the user's own images).
  boardable?: boolean
}>()
const emit = defineEmits<{ open: [index: number] }>()

// Masonry without known image sizes: items go round-robin into columns, so rank order reads left to right,
// row by row (CSS columns would fill top to bottom and bury the best hit's neighbours far down).
const bp = useBreakpoints(breakpointsTailwind)
const cols = computed(() => (bp['2xl'].value ? 5 : bp.lg.value ? 4 : bp.md.value ? 3 : 2))
const columns = computed(() => {
  const out: { item: GridItem; index: number }[][] = Array.from({ length: cols.value }, () => [])
  props.items.forEach((item, index) => out[index % cols.value]!.push({ item, index }))
  return out
})

const best = computed(() => Math.max(0, ...props.items.map((i) => i.score ?? 0)))
const relevance = (s = 0) => (best.value > 0 ? Math.max(0.04, s / best.value) : 0)

const loaded = reactive(new Set<string>())
const broken = reactive(new Set<string>())
const placeholder = (i: number) => `${[150, 210, 180, 240, 170][i % 5]}px`

async function onError(item: GridItem) {
  if (!(await renewUrl(item))) broken.add(item.id)
}
</script>

<template>
  <div class="flex gap-3 sm:gap-4" aria-live="off">
    <template v-if="loading && !items.length">
      <div v-for="c in cols" :key="c" class="flex min-w-0 flex-1 flex-col gap-3 sm:gap-4" aria-hidden="true">
        <Skeleton v-for="r in 4" :key="r" :height="placeholder(c + r * 2)" border-radius="1rem" />
      </div>
    </template>
    <ul v-for="(col, c) in columns" v-else :key="c" class="flex min-w-0 flex-1 flex-col gap-3 sm:gap-4">
      <li v-for="{ item, index } in col" :key="item.id" class="group/li relative">
        <m.button
          type="button"
          class="group relative block w-full overflow-hidden rounded-2xl bg-surface-200 text-left dark:bg-surface-800"
          :aria-label="`${item.filename} öffnen`"
          :initial="{ opacity: 0, y: 14 }"
          :animate="{ opacity: 1, y: 0 }"
          :transition="{ duration: 0.4, delay: Math.min(index % 24, 14) * 0.035, ease: [0.22, 1, 0.36, 1] }"
          :while-press="{ scale: 0.98 }"
          @click="emit('open', index)"
        >
          <div
            v-if="broken.has(item.id)"
            class="grid h-40 place-items-center text-surface-400"
            role="img"
            :aria-label="`${item.filename}: Bild nicht verfügbar`"
          >
            <i class="pi pi-image text-2xl" aria-hidden="true" />
          </div>
          <img
            v-else
            :src="item.url"
            :alt="item.filename"
            loading="lazy"
            decoding="async"
            class="img-fade block h-auto w-full transition-transform duration-500 ease-out group-hover:scale-[1.03]"
            :class="{ 'is-loaded': loaded.has(item.id) }"
            :style="loaded.has(item.id) ? undefined : { minHeight: placeholder(index) }"
            @load="loaded.add(item.id)"
            @error="onError(item)"
          />

          <span
            class="pointer-events-none absolute inset-x-0 bottom-0 bg-gradient-to-t from-black/70 via-black/25 to-transparent px-3 pb-3 pt-10 text-xs font-medium text-white opacity-0 transition-opacity duration-300 group-hover:opacity-100 group-focus-visible:opacity-100"
          >
            <span class="line-clamp-1">{{ item.filename }}</span>
          </span>

          <span v-if="showStatus && item.status && item.status !== 'indexed'" class="absolute left-2 top-2">
            <StatusBadge :kind="imageStatus[item.status][0]" :label="imageStatus[item.status][1]" />
          </span>

          <span
            v-if="relevance && item.score !== undefined"
            class="absolute inset-x-2 bottom-2 h-1 overflow-hidden rounded-full bg-black/25 backdrop-blur-sm"
            role="meter"
            aria-label="Relevanz im Vergleich zum besten Treffer"
            aria-valuemin="0"
            aria-valuemax="100"
            :aria-valuenow="Math.round(relevance(item.score) * 100)"
          >
            <span
              class="block h-full rounded-full bg-white/90"
              :style="{ width: `${relevance(item.score) * 100}%` }"
            />
          </span>
        </m.button>
        <BoardButtons
          v-if="boardable"
          kind="image"
          :id="item.id"
          overlay
          class="absolute right-2 top-2 transition-opacity focus-within:opacity-100 group-hover/li:opacity-100"
          :class="{ '[@media(hover:hover)]:opacity-0': !isOn(favorites, 'image', item.id) }"
        />
      </li>
    </ul>
  </div>
</template>
