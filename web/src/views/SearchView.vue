<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute, useRouter, type LocationQueryValue } from 'vue-router'
import { m } from 'motion-v'
import { useToast } from 'primevue/usetoast'
import Button from 'primevue/button'
import { getImage, search, similar, type ImageItem, type SearchResponse } from '../api'
import { ApiError, errorText, isAbort } from '../http'
import ImageGrid, { type GridItem } from '../components/ImageGrid.vue'
import Lightbox from '../components/Lightbox.vue'

const EXAMPLES = ['ein Hund am Strand', 'red sports car', 'Berge im Schnee', 'a bowl of fruit']
const MAX_REFINE = 5
const DEBOUNCE_MS = 350

const route = useRoute()
const router = useRouter()
const toast = useToast()

const input = ref('')
const loading = ref(false)
const error = ref('')
const data = ref<SearchResponse | null>(null)
const open = ref<number | null>(null)
const source = ref<ImageItem | null>(null) // the reference image in "similar" mode
const field = ref<HTMLInputElement | null>(null)

const str = (v: LocationQueryValue | LocationQueryValue[] | undefined) => (typeof v === 'string' ? v : '')
const ids = (v: LocationQueryValue | LocationQueryValue[] | undefined) => str(v).split(',').filter(Boolean)

// The URL is the source of truth: ?q= (with optional like/unlike) or ?similar=ID.
const q = computed(() => str(route.query.q).trim())
const similarId = computed(() => str(route.query.similar))
const like = computed(() => ids(route.query.like))
const unlike = computed(() => ids(route.query.unlike))
const mode = computed(() => (similarId.value ? 'similar' : q.value ? 'search' : 'idle'))

// Names for the refinement chips; unknown after a reload, then the short ID is shown.
const known = new Map<string, string>()
const label = (id: string) => known.get(id) ?? `Bild ${id.slice(0, 8)}`

let controller: AbortController | null = null
let previousIds = ''

async function run() {
  controller?.abort()
  error.value = ''
  if (mode.value === 'idle') {
    data.value = null
    loading.value = false
    return
  }
  const mine = (controller = new AbortController())
  loading.value = true
  const refined = like.value.length + unlike.value.length > 0
  try {
    const res =
      mode.value === 'similar'
        ? await similar(similarId.value, 24, mine.signal)
        : await search(q.value, { like: like.value, unlike: unlike.value, signal: mine.signal })
    if (mine.signal.aborted) return
    const hitIds = res.results.map((r) => r.id).join()
    // An older backend ignores like/unlike silently; identical results are the only hint.
    if (refined && hitIds === previousIds) {
      toast.add({
        severity: 'info',
        summary: 'Keine Veränderung',
        detail: 'Die Verfeinerung hat die Treffer nicht verändert. Möglicherweise unterstützt der Server sie noch nicht.',
        life: 5000,
      })
    }
    previousIds = hitIds
    data.value = res
    for (const r of res.results) known.set(r.id, r.filename)
  } catch (e) {
    if (isAbort(e) || mine.signal.aborted) return
    data.value = null
    error.value = describe(e)
    // The error card says it in place; a toast only for the newer features, whose failure may be a backend gap.
    if (mode.value === 'similar' || refined) {
      toast.add({ severity: 'error', summary: mode.value === 'similar' ? 'Ähnliche Bilder' : 'Verfeinerung', detail: error.value, life: 6000 })
    }
  } finally {
    if (controller === mine) loading.value = false
  }
}

function describe(e: unknown): string {
  // Until the backend has GET /images/{id}/similar, it answers 400/404/405 for that path. A 404 with the API's own
  // "not_found" code is a real missing image and keeps its normal message.
  if (mode.value === 'similar' && e instanceof ApiError && [400, 404, 405].includes(e.status) && e.code !== 'not_found') {
    return 'Die Suche nach ähnlichen Bildern ist auf dem Server noch nicht verfügbar.'
  }
  return errorText(e)
}

watch(
  () => [q.value, similarId.value, like.value.join(), unlike.value.join()],
  () => {
    if (route.name !== 'search') return // leaving the page (exit animation still running)
    if (input.value.trim() !== q.value) input.value = q.value // also empties the field in "similar" mode
    open.value = null
    run()
  },
  { immediate: true },
)

watch(
  similarId,
  async (id) => {
    source.value = null
    if (!id) return
    try {
      source.value = await getImage(id)
    } catch {
      // The header then just shows no thumbnail.
    }
  },
  { immediate: true },
)

// Search while typing (debounced); a new text drops the refinement.
let timer: ReturnType<typeof setTimeout> | undefined
watch(input, (v) => {
  clearTimeout(timer)
  if (v.trim() === q.value) return
  timer = setTimeout(() => commit(), DEBOUNCE_MS)
})
onBeforeUnmount(() => {
  clearTimeout(timer)
  controller?.abort()
})

function commit() {
  clearTimeout(timer)
  const text = input.value.trim()
  if (text === q.value && !similarId.value) return void run() // Enter on the same text searches again
  router.replace({ query: text ? { q: text } : {} })
}

function pick(example: string) {
  input.value = example
  commit()
}

function clear() {
  input.value = ''
  commit()
  field.value?.focus()
}

function refine(item: GridItem, kind: 'like' | 'unlike') {
  const other = kind === 'like' ? 'unlike' : 'like'
  const list = [item.id, ...(kind === 'like' ? like.value : unlike.value).filter((id) => id !== item.id)]
  if (list.length > MAX_REFINE) {
    toast.add({ severity: 'warn', summary: 'Höchstens 5 Bilder', detail: 'Das älteste Bild wurde aus der Verfeinerung entfernt.', life: 4000 })
  }
  known.set(item.id, item.filename)
  const query = {
    q: q.value,
    [kind]: list.slice(0, MAX_REFINE).join(','),
    [other]: (kind === 'like' ? unlike.value : like.value).filter((id) => id !== item.id).join(','),
  }
  router.replace({ query: Object.fromEntries(Object.entries(query).filter(([, v]) => v)) })
}

function dropRefinement(kind: 'like' | 'unlike', id?: string) {
  const query = { ...route.query }
  const rest = (kind === 'like' ? like.value : unlike.value).filter((x) => id && x !== id)
  if (rest.length) query[kind] = rest.join(',')
  else delete query[kind]
  router.replace({ query })
}

function showSimilar(item: GridItem) {
  known.set(item.id, item.filename)
  router.push({ query: { similar: item.id } })
}

const hits = computed<GridItem[]>(() => data.value?.results ?? [])
const refinements = computed(() => [
  ...like.value.map((id) => ({ id, kind: 'like' as const })),
  ...unlike.value.map((id) => ({ id, kind: 'unlike' as const })),
])
</script>

<template>
  <section :class="mode === 'idle' ? 'pt-[8vh] sm:pt-[14vh]' : ''">
    <m.div v-if="mode === 'idle'" class="mb-8 text-center" :initial="{ opacity: 0, y: 10 }" :animate="{ opacity: 1, y: 0 }">
      <h1 class="text-3xl font-semibold tracking-tight text-balance sm:text-5xl">Finde Bilder mit Worten</h1>
      <p class="muted mx-auto mt-3 max-w-xl text-pretty sm:text-lg">
        Beschreibe, was zu sehen sein soll, auf Deutsch oder Englisch. Die Suche versteht Inhalte, nicht Dateinamen.
      </p>
    </m.div>
    <h1 v-else class="sr-only">Suche</h1>

    <form
      role="search"
      class="mx-auto max-w-3xl"
      :class="mode !== 'idle' ? 'sticky top-[calc(env(safe-area-inset-top)+4rem)] z-30 md:top-[calc(env(safe-area-inset-top)+5rem)]' : ''"
      @submit.prevent="commit"
    >
      <label for="q" class="sr-only">Suchtext</label>
      <div
        class="group relative flex items-center rounded-2xl border border-surface-200 bg-white shadow-[0_2px_6px_rgb(0_0_0/0.04),0_12px_32px_-12px_rgb(0_0_0/0.15)] transition focus-within:border-primary focus-within:ring-4 focus-within:ring-primary/15 dark:border-surface-700 dark:bg-surface-900"
      >
        <i
          class="pi absolute left-4 text-lg text-surface-400"
          :class="loading ? 'pi-spin pi-spinner' : 'pi-search'"
          aria-hidden="true"
        />
        <input
          id="q"
          ref="field"
          v-model="input"
          type="search"
          enterkeyhint="search"
          maxlength="500"
          autocomplete="off"
          spellcheck="false"
          :placeholder="mode === 'similar' ? 'Neue Suche …' : 'z. B. ein Hund am Strand'"
          class="h-14 w-full min-w-0 rounded-2xl bg-transparent pl-12 pr-12 text-base outline-none placeholder:text-surface-400 sm:h-16 sm:text-lg [&::-webkit-search-cancel-button]:hidden"
          :autofocus="mode === 'idle'"
        />
        <button
          v-if="input"
          type="button"
          class="absolute right-2 grid size-11 place-items-center rounded-xl text-surface-400 transition hover:bg-surface-100 hover:text-surface-700 dark:hover:bg-surface-800 dark:hover:text-surface-200"
          aria-label="Suchtext löschen"
          @click="clear"
        >
          <i class="pi pi-times" aria-hidden="true" />
        </button>
      </div>
    </form>

    <div v-if="mode === 'idle'" class="mx-auto mt-6 flex max-w-3xl flex-wrap justify-center gap-2">
      <m.button
        v-for="(ex, i) in EXAMPLES"
        :key="ex"
        type="button"
        class="min-h-11 rounded-full border border-surface-200 bg-white px-4 text-sm text-surface-700 transition-colors hover:border-primary hover:text-primary dark:border-surface-700 dark:bg-surface-900 dark:text-surface-300 dark:hover:text-primary"
        :initial="{ opacity: 0, y: 8 }"
        :animate="{ opacity: 1, y: 0 }"
        :transition="{ delay: 0.1 + i * 0.05 }"
        :while-press="{ scale: 0.95 }"
        @click="pick(ex)"
      >
        {{ ex }}
      </m.button>
    </div>
  </section>

  <section v-if="mode !== 'idle'" class="mt-6" aria-labelledby="results-title">
    <div class="mb-4 flex flex-wrap items-center gap-x-3 gap-y-2">
      <template v-if="mode === 'similar'">
        <img
          v-if="source"
          :src="source.url"
          alt=""
          class="size-11 rounded-xl object-cover ring-1 ring-surface-200 dark:ring-surface-700"
        />
        <div class="min-w-0">
          <h2 id="results-title" class="font-semibold">Ähnliche Bilder</h2>
          <p class="muted truncate text-sm">wie {{ source?.filename ?? label(similarId) }}</p>
        </div>
      </template>
      <h2 v-else id="results-title" class="text-sm" aria-live="polite">
        <span v-if="data" class="font-semibold">{{ data.results.length }} Treffer</span>
        <span v-else-if="loading" class="muted">Suche läuft …</span>
        <span v-if="data" class="muted"> für „{{ q }}“</span>
        <span v-if="data?.translated_query" class="muted" :title="`Die Suche läuft auf Englisch: ${data.translated_query}`">
          · gesucht als „{{ data.translated_query }}“
        </span>
      </h2>
      <span v-if="data?.model" class="muted ml-auto hidden text-xs sm:inline" :title="`Modell: ${data.model}`">
        {{ data.model }}
      </span>
    </div>

    <div v-if="refinements.length && mode === 'search'" class="mb-4 flex flex-wrap items-center gap-2">
      <span
        v-for="r in refinements"
        :key="r.kind + r.id"
        class="inline-flex min-h-9 items-center gap-1.5 rounded-full pl-3 pr-1 text-sm"
        :class="
          r.kind === 'like'
            ? 'bg-emerald-50 text-emerald-800 dark:bg-emerald-400/10 dark:text-emerald-300'
            : 'bg-red-50 text-red-700 dark:bg-red-400/10 dark:text-red-300'
        "
      >
        <i :class="r.kind === 'like' ? 'pi pi-thumbs-up' : 'pi pi-thumbs-down'" class="text-xs" aria-hidden="true" />
        <span class="max-w-40 truncate">{{ r.kind === 'like' ? 'Mehr wie' : 'Weniger wie' }} {{ label(r.id) }}</span>
        <button
          type="button"
          class="grid size-8 place-items-center rounded-full hover:bg-black/5 dark:hover:bg-white/10"
          :aria-label="`Verfeinerung ${label(r.id)} entfernen`"
          @click="dropRefinement(r.kind, r.id)"
        >
          <i class="pi pi-times text-xs" aria-hidden="true" />
        </button>
      </span>
      <Button
        label="Zurücksetzen"
        text
        size="small"
        @click="router.replace({ query: { q } })"
      />
    </div>

    <div v-if="error" class="card mx-auto max-w-lg p-8 text-center" role="alert">
      <span class="mx-auto grid size-12 place-items-center rounded-full bg-red-50 text-red-600 dark:bg-red-400/10 dark:text-red-300">
        <i class="pi pi-exclamation-triangle text-xl" aria-hidden="true" />
      </span>
      <p class="mt-4 font-medium">{{ error }}</p>
      <div class="mt-5 flex flex-wrap justify-center gap-2">
        <Button label="Erneut versuchen" icon="pi pi-refresh" @click="run" />
        <Button
          v-if="mode === 'similar'"
          label="Zurück"
          severity="secondary"
          @click="router.back()"
        />
        <Button
          v-else-if="refinements.length"
          label="Ohne Verfeinerung"
          severity="secondary"
          @click="router.replace({ query: { q } })"
        />
      </div>
    </div>

    <div v-else-if="data && !data.results.length && !loading" class="mx-auto max-w-lg py-12 text-center">
      <span class="mx-auto grid size-14 place-items-center rounded-full bg-surface-100 text-surface-500 dark:bg-surface-800">
        <i class="pi pi-image text-2xl" aria-hidden="true" />
      </span>
      <p class="mt-4 text-lg font-semibold">Keine passenden Bilder</p>
      <p class="muted mt-1">
        Versuche eine andere Beschreibung oder lade zuerst Bilder hoch.
      </p>
      <div class="mt-5 flex justify-center gap-2">
        <Button label="Bilder hochladen" icon="pi pi-cloud-upload" severity="secondary" @click="router.push({ name: 'upload' })" />
      </div>
    </div>

    <div v-else :class="{ 'opacity-60 transition-opacity': loading && hits.length }">
      <ImageGrid :items="hits" :loading="loading" relevance boardable @open="open = $event" />
    </div>

    <Lightbox
      v-model:index="open"
      :items="hits"
      :context="mode === 'search' ? 'search' : 'similar'"
      @similar="showSimilar"
      @like="refine($event, 'like')"
      @unlike="refine($event, 'unlike')"
    />
  </section>
</template>
