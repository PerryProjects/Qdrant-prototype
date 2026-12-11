<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { AnimatePresence, m } from 'motion-v'
import { useEventListener } from '@vueuse/core'
import { getImage, renewUrl, type ImageItem } from '../api'
import { formatBytes, formatDate } from '../format'
import StatusBadge, { imageStatus } from './StatusBadge.vue'
import BoardButtons from './BoardButtons.vue'
import type { GridItem } from './ImageGrid.vue'

const props = withDefaults(defineProps<{
  items: GridItem[]
  // "search" enables "Mehr davon" / "Weniger davon".
  context?: 'search' | 'similar' | 'library'
  hasMore?: boolean
  // Shows the star and the board menu (off for someone else's images).
  boardable?: boolean
}>(), { boardable: true })
const index = defineModel<number | null>('index', { required: true })
const emit = defineEmits<{ (e: 'similar' | 'like' | 'unlike', item: GridItem): void; (e: 'end'): void }>()

const actions = computed(() => [
  { event: 'similar' as const, label: 'Ähnliche Bilder', icon: 'pi pi-clone', primary: true },
  ...(props.context === 'search'
    ? [
        { event: 'like' as const, label: 'Mehr davon', icon: 'pi pi-thumbs-up', primary: false },
        { event: 'unlike' as const, label: 'Weniger davon', icon: 'pi pi-thumbs-down', primary: false },
      ]
    : []),
])
const item = computed(() => (index.value === null ? null : (props.items[index.value] ?? null)))
const details = ref<ImageItem | null>(null)
const direction = ref(0)
const dialog = ref<HTMLElement | null>(null)
let opener: HTMLElement | null = null

function go(step: number) {
  if (index.value === null) return
  const next = index.value + step
  if (next >= props.items.length && props.hasMore) emit('end')
  if (next < 0 || next >= props.items.length) return
  direction.value = step
  index.value = next
}
const close = () => (index.value = null)

// Size, date and status are not part of search hits, so they are loaded per image.
watch(
  () => item.value?.id,
  async (id) => {
    details.value = null
    if (!id) return
    try {
      const d = await getImage(id)
      if (item.value?.id === id) details.value = d
    } catch {
      // Metadata is optional; the image itself is still shown.
    }
    for (const n of [props.items[index.value! + 1], props.items[index.value! - 1]]) if (n) new Image().src = n.url
  },
)

// Open/close side effects: scroll lock, focus in and back out.
watch(
  () => index.value !== null,
  async (open) => {
    document.documentElement.style.overflow = open ? 'hidden' : ''
    if (open) {
      opener = document.activeElement as HTMLElement | null
      await nextTick()
      dialog.value?.querySelector<HTMLElement>('[data-autofocus]')?.focus()
    } else {
      opener?.focus()
    }
  },
)
onBeforeUnmount(() => (document.documentElement.style.overflow = ''))

useEventListener(window, 'keydown', (e: KeyboardEvent) => index.value !== null && onKey(e))

function onKey(e: KeyboardEvent) {
  if (e.key === 'Escape') close()
  else if (e.key === 'ArrowRight') go(1)
  else if (e.key === 'ArrowLeft') go(-1)
  else if (e.key === 'Tab' && dialog.value) {
    // Keep focus inside the dialog.
    const f = [...dialog.value.querySelectorAll<HTMLElement>('button:not([disabled]), a[href]')]
    const first = f[0]
    const last = f[f.length - 1]
    if (e.shiftKey && document.activeElement === first) (e.preventDefault(), last?.focus())
    else if (!e.shiftKey && document.activeElement === last) (e.preventDefault(), first?.focus())
  }
}

// Swipe: left/right to browse, down to close.
let start: { x: number; y: number } | null = null
const onTouchStart = (e: TouchEvent) => (start = { x: e.touches[0]!.clientX, y: e.touches[0]!.clientY })
function onTouchEnd(e: TouchEvent) {
  if (!start) return
  const dx = e.changedTouches[0]!.clientX - start.x
  const dy = e.changedTouches[0]!.clientY - start.y
  start = null
  if (Math.abs(dx) > 50 && Math.abs(dx) > Math.abs(dy)) go(dx < 0 ? 1 : -1)
  else if (dy > 90) close()
}

async function onImgError() {
  if (item.value) await renewUrl(item.value)
}
</script>

<template>
  <Teleport to="body">
    <AnimatePresence>
      <m.div
        v-if="item"
        class="fixed inset-0 z-50 bg-black/95 text-white backdrop-blur-sm"
        :initial="{ opacity: 0 }"
        :animate="{ opacity: 1 }"
        :exit="{ opacity: 0 }"
        :transition="{ duration: 0.2 }"
      >
       <div ref="dialog" class="flex h-full flex-col" role="dialog" aria-modal="true" :aria-label="`Bild: ${item.filename}`">
        <div class="flex items-center gap-2 px-3 pt-[calc(env(safe-area-inset-top)+0.5rem)] pb-2 sm:px-5">
          <span class="text-sm tabular-nums text-white/70" aria-live="polite">
            {{ (index ?? 0) + 1 }} / {{ items.length }}
          </span>
          <BoardButtons v-if="boardable" kind="image" :id="item.id" overlay class="ml-auto" />
          <a
            :href="item.url"
            target="_blank"
            rel="noopener"
            :class="{ 'ml-auto': !boardable }"
            class="grid size-11 place-items-center rounded-full text-white/80 transition hover:bg-white/10 hover:text-white"
            aria-label="Original in neuem Tab öffnen"
            title="Original öffnen"
          >
            <i class="pi pi-external-link" aria-hidden="true" />
          </a>
          <button
            type="button"
            data-autofocus
            class="grid size-11 place-items-center rounded-full text-white/80 transition hover:bg-white/10 hover:text-white"
            aria-label="Schließen (Esc)"
            title="Schließen (Esc)"
            @click="close"
          >
            <i class="pi pi-times text-lg" aria-hidden="true" />
          </button>
        </div>

        <div
          class="relative flex min-h-0 flex-1 items-center justify-center px-2 sm:px-16"
          @touchstart.passive="onTouchStart"
          @touchend="onTouchEnd"
          @click.self="close"
        >
          <m.img
            :key="item.id"
            :src="item.url"
            :alt="item.filename"
            class="max-h-full max-w-full select-none rounded-lg object-contain shadow-2xl"
            draggable="false"
            :initial="{ opacity: 0, x: direction * 48, scale: 0.97 }"
            :animate="{ opacity: 1, x: 0, scale: 1 }"
            :transition="{ duration: 0.3, ease: [0.22, 1, 0.36, 1] }"
            @error="onImgError"
          />
          <button
            type="button"
            class="absolute left-2 top-1/2 hidden size-12 -translate-y-1/2 place-items-center rounded-full bg-white/10 text-white transition hover:bg-white/20 disabled:opacity-0 sm:grid"
            aria-label="Vorheriges Bild (Pfeil links)"
            :disabled="!index"
            @click="go(-1)"
          >
            <i class="pi pi-chevron-left" aria-hidden="true" />
          </button>
          <button
            type="button"
            class="absolute right-2 top-1/2 hidden size-12 -translate-y-1/2 place-items-center rounded-full bg-white/10 text-white transition hover:bg-white/20 disabled:opacity-0 sm:grid"
            aria-label="Nächstes Bild (Pfeil rechts)"
            :disabled="(index ?? 0) >= items.length - 1"
            @click="go(1)"
          >
            <i class="pi pi-chevron-right" aria-hidden="true" />
          </button>
        </div>

        <div class="mx-auto w-full max-w-3xl px-4 pt-3 pb-[calc(env(safe-area-inset-bottom)+1rem)]">
          <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
            <h2 class="min-w-0 max-w-full truncate text-base font-semibold">{{ item.filename }}</h2>
            <StatusBadge
              v-if="details"
              :kind="imageStatus[details.status][0]"
              :label="imageStatus[details.status][1]"
            />
          </div>
          <p class="mt-1 min-h-5 text-sm text-white/60">
            <template v-if="details">{{ formatBytes(details.size_bytes) }} · {{ formatDate(details.created_at) }}</template>
          </p>
          <div class="mt-3 grid gap-2 sm:flex" :class="context === 'search' ? 'grid-cols-3' : 'grid-cols-1'">
            <button
              v-for="a in actions"
              :key="a.event"
              type="button"
              class="flex min-h-14 flex-col items-center justify-center gap-1 rounded-2xl px-3 text-xs font-medium transition active:scale-95 sm:min-h-11 sm:flex-row sm:gap-2 sm:rounded-full sm:px-4 sm:text-sm"
              :class="a.primary ? 'bg-primary text-primary-contrast hover:bg-primary-emphasis' : 'bg-white/10 text-white hover:bg-white/20'"
              @click="emit(a.event, item)"
            >
              <i :class="a.icon" aria-hidden="true" />
              {{ a.label }}
            </button>
          </div>
        </div>
       </div>
      </m.div>
    </AnimatePresence>
  </Teleport>
</template>
