<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute, useRouter, type LocationQueryValue } from 'vue-router'
import { m } from 'motion-v'
import Button from 'primevue/button'
import Skeleton from 'primevue/skeleton'
import ToggleSwitch from 'primevue/toggleswitch'
import Select from 'primevue/select'
import TemplateCard from '../components/TemplateCard.vue'
import TemplateDrawer from '../components/TemplateDrawer.vue'
import TemplatesNav from '../components/TemplatesNav.vue'
import {
  searchTemplates,
  searchTemplatesByImage,
  templateFacets,
  type TemplateFacets,
  type TemplateFilter,
  type TemplateHit,
  type TemplateSearchResponse,
} from '../api'
import { errorText, isAbort, MAX_UPLOAD_MIB } from '../http'

const EXAMPLES = ['Black-Friday-Angebot', 'Willkommensmail für neue Kunden', 'abandoned cart reminder', 'dunkles Design mit großem Produktfoto']
const DEBOUNCE_MS = 350
const PAGE = 24
const MAX = 48 // the API returns at most 50

const route = useRoute()
const router = useRouter()

const input = ref('')
const loading = ref(false)
const error = ref('')
const data = ref<TemplateSearchResponse | null>(null)
const field = ref<HTMLInputElement | null>(null)

const str = (v: LocationQueryValue | LocationQueryValue[] | undefined) => (typeof v === 'string' ? v : '')

const list = (v: LocationQueryValue | LocationQueryValue[] | undefined) =>
  (Array.isArray(v) ? v : [v]).filter((x): x is string => typeof x === 'string' && x !== '')

// The URL is the source of truth: ?q=, &text=1 (by text only), &n= (number of results), filters &cat= (repeated),
// &company=, &from=, &to=. A search by picture is not in the URL (the file stays in the page).
const q = computed(() => str(route.query.q).trim())
const visual = computed(() => str(route.query.text) !== '1')
const limit = computed(() => Math.min(MAX, Math.max(PAGE, Number(str(route.query.n)) || PAGE)))
const filter = computed<TemplateFilter>(() => ({
  categories: list(route.query.cat),
  company: str(route.query.company),
  yearFrom: Number(str(route.query.from)) || undefined,
  yearTo: Number(str(route.query.to)) || undefined,
}))
const filterCount = computed(
  () => filter.value.categories!.length + (filter.value.company ? 1 : 0) + (filter.value.yearFrom || filter.value.yearTo ? 1 : 0),
)

// Search by picture: an uploaded or pasted screenshot (or any image).
const picture = ref<File | null>(null)
const pictureUrl = computed(() => (picture.value ? URL.createObjectURL(picture.value) : ''))
watch(pictureUrl, (_, old) => old && URL.revokeObjectURL(old))
const pictureInput = ref<HTMLInputElement | null>(null)

function usePicture(file: File | undefined | null) {
  if (!file) return
  if (!file.type.startsWith('image/')) return void (error.value = 'Bitte ein Bild wählen (PNG, JPEG, GIF).')
  if (file.size > MAX_UPLOAD_MIB * 1024 * 1024) return void (error.value = `Das Bild ist zu groß (höchstens ${MAX_UPLOAD_MIB} MiB).`)
  input.value = ''
  picture.value = file
  if (q.value) setQuery({ q: '', n: '' })
  else run()
}

function dropPicture() {
  picture.value = null
  if (pictureInput.value) pictureInput.value.value = ''
  run()
}

// Pasting an image anywhere on the page searches by it (e.g. a screenshot from the clipboard).
function onPaste(e: ClipboardEvent) {
  const file = [...(e.clipboardData?.files ?? [])].find((f) => f.type.startsWith('image/'))
  if (file) {
    e.preventDefault()
    usePicture(file)
  }
}
window.addEventListener('paste', onPaste)
onBeforeUnmount(() => {
  window.removeEventListener('paste', onPaste)
  if (pictureUrl.value) URL.revokeObjectURL(pictureUrl.value)
})

const searching = computed(() => !!q.value || !!picture.value)

const facets = ref<TemplateFacets | null>(null)
const showFilters = ref(false)
templateFacets()
  .then((f) => (facets.value = f))
  .catch(() => {}) // without facets the filter panel offers nothing to pick; the search still works
const categoryOptions = computed(() =>
  (facets.value?.categories ?? [])
    .filter((c) => !filter.value.categories!.includes(c.value))
    .map((c) => ({ label: `${c.value} (${c.count})`, value: c.value })),
)
const companyOptions = computed(() => (facets.value?.companies ?? []).map((c) => ({ label: `${c.value} (${c.count})`, value: c.value })))
const yearOptions = computed(() => (facets.value?.years ?? []).map((y) => ({ label: y.value, value: y.value })))

function setFilter(next: { cat?: string[]; company?: string; from?: string; to?: string }) {
  const f = filter.value
  const query: Record<string, string | string[]> = {
    q: q.value,
    text: visual.value ? '' : '1',
    cat: next.cat ?? f.categories!,
    company: next.company ?? f.company ?? '',
    from: next.from ?? (f.yearFrom ? String(f.yearFrom) : ''),
    to: next.to ?? (f.yearTo ? String(f.yearTo) : ''),
  }
  router.replace({ query: Object.fromEntries(Object.entries(query).filter(([, v]) => v.length)) })
}
const clearFilters = () => setFilter({ cat: [], company: '', from: '', to: '' })

let controller: AbortController | null = null

async function run() {
  controller?.abort()
  error.value = ''
  if (!searching.value) {
    data.value = null
    loading.value = false
    return
  }
  const mine = (controller = new AbortController())
  loading.value = true
  try {
    const opts = { limit: limit.value, filter: filter.value, signal: mine.signal }
    const res = picture.value && !q.value
      ? await searchTemplatesByImage(picture.value, opts)
      : await searchTemplates(q.value, { ...opts, visual: visual.value })
    if (!mine.signal.aborted) data.value = res
  } catch (e) {
    if (isAbort(e) || mine.signal.aborted) return
    data.value = null
    error.value = errorText(e)
  } finally {
    if (controller === mine) loading.value = false
  }
}

watch(
  () => [q.value, visual.value, limit.value, JSON.stringify(filter.value)],
  () => {
    if (route.name !== 'templates') return // leaving the page (exit animation still running)
    if (input.value.trim() !== q.value) input.value = q.value
    if (q.value) picture.value = null // a text search replaces the picture
    run()
  },
  { immediate: true },
)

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

function setQuery(next: Record<string, string>) {
  const query = { ...route.query, q: q.value, text: visual.value ? '' : '1', n: limit.value > PAGE ? String(limit.value) : '', ...next }
  router.replace({ query: Object.fromEntries(Object.entries(query).filter(([, v]) => v !== '' && v != null)) })
}

function commit() {
  clearTimeout(timer)
  const text = input.value.trim()
  if (text === q.value) return void run() // Enter on the same text searches again
  setQuery({ q: text, n: '' })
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

const visualModel = computed({
  get: () => visual.value,
  set: (on: boolean) => setQuery({ text: on ? '' : '1' }),
})

const hits = computed<TemplateHit[]>(() => data.value?.results ?? [])
const canLoadMore = computed(() => hits.value.length === limit.value && limit.value < MAX)

const selected = ref<TemplateHit | null>(null)
</script>

<template>
  <TemplatesNav />
  <section :class="!searching ? 'pt-[4vh] sm:pt-[10vh]' : ''">
    <m.div v-if="!searching" class="mb-8 text-center" :initial="{ opacity: 0, y: 10 }" :animate="{ opacity: 1, y: 0 }">
      <h1 class="text-3xl font-semibold tracking-tight text-balance sm:text-5xl">E-Mail-Vorlagen finden</h1>
      <p class="muted mx-auto mt-3 max-w-xl text-pretty sm:text-lg">
        Beschreibe Anlass, Inhalt oder Aussehen einer Mail, auf Deutsch oder Englisch, oder such mit einem Screenshot.
        Gesucht wird in einer gemeinsamen Bibliothek von Marketing-Mails.
      </p>
    </m.div>
    <h1 v-else class="sr-only">Vorlagen</h1>

    <form
      role="search"
      class="mx-auto max-w-3xl"
      :class="searching ? 'sticky top-[calc(env(safe-area-inset-top)+4rem)] z-30 md:top-[calc(env(safe-area-inset-top)+5rem)]' : ''"
      @submit.prevent="commit"
    >
      <label for="tq" class="sr-only">Suchtext</label>
      <div
        class="group relative flex items-center rounded-2xl border border-surface-200 bg-white shadow-[0_2px_6px_rgb(0_0_0/0.04),0_12px_32px_-12px_rgb(0_0_0/0.15)] transition focus-within:border-primary focus-within:ring-4 focus-within:ring-primary/15 dark:border-surface-700 dark:bg-surface-900"
      >
        <i
          class="pi absolute left-4 text-lg text-surface-400"
          :class="loading ? 'pi-spin pi-spinner' : 'pi-envelope'"
          aria-hidden="true"
        />
        <input
          id="tq"
          ref="field"
          v-model="input"
          type="search"
          enterkeyhint="search"
          maxlength="500"
          autocomplete="off"
          spellcheck="false"
          placeholder="z. B. Black-Friday-Angebot"
          class="h-14 w-full min-w-0 rounded-2xl bg-transparent pl-12 pr-24 text-base outline-none placeholder:text-surface-400 sm:h-16 sm:text-lg [&::-webkit-search-cancel-button]:hidden"
          :autofocus="!searching"
        />
        <button
          type="button"
          class="absolute right-2 grid size-11 place-items-center rounded-xl text-surface-500 transition hover:bg-surface-100 hover:text-primary dark:hover:bg-surface-800"
          aria-label="Mit einem Bild suchen (Screenshot hochladen)"
          title="Mit einem Bild suchen – oder einen Screenshot einfügen (Strg+V)"
          @click="pictureInput?.click()"
        >
          <i class="pi pi-image" aria-hidden="true" />
        </button>
        <input
          ref="pictureInput"
          type="file"
          accept="image/png,image/jpeg,image/gif,image/webp"
          class="hidden"
          @change="usePicture(($event.target as HTMLInputElement).files?.[0])"
        />
        <button
          v-if="input"
          type="button"
          class="absolute right-13 grid size-11 place-items-center rounded-xl text-surface-400 transition hover:bg-surface-100 hover:text-surface-700 dark:hover:bg-surface-800 dark:hover:text-surface-200"
          aria-label="Suchtext löschen"
          @click="clear"
        >
          <i class="pi pi-times" aria-hidden="true" />
        </button>
      </div>
    </form>

    <div v-if="picture" class="mx-auto mt-3 flex max-w-3xl items-center gap-3 rounded-2xl border border-primary/40 bg-primary-50/60 p-2 pr-3 dark:bg-primary-400/10">
      <img :src="pictureUrl" alt="Dein Suchbild" class="size-14 rounded-xl object-cover object-top" />
      <p class="min-w-0 flex-1 text-sm">
        <span class="font-medium">Suche nach Aussehen</span>
        <span class="muted block truncate">{{ picture.name || 'Eingefügtes Bild' }} · Mails mit ähnlichem Screenshot</span>
      </p>
      <Button icon="pi pi-times" text rounded aria-label="Suchbild entfernen" @click="dropPicture" />
    </div>

    <div class="mx-auto mt-3 flex max-w-3xl flex-wrap items-center justify-center gap-x-5 gap-y-2 text-sm">
      <span v-if="!picture" class="flex items-center gap-3">
        <ToggleSwitch v-model="visualModel" input-id="visual" />
        <label for="visual" class="cursor-pointer select-none">
          Auch nach Aussehen suchen
          <span class="muted">(Screenshots)</span>
        </label>
      </span>
      <button
        type="button"
        class="inline-flex min-h-11 items-center gap-2 rounded-full px-3 font-medium transition hover:bg-surface-100 dark:hover:bg-surface-800"
        :aria-expanded="showFilters"
        aria-controls="tfilters"
        @click="showFilters = !showFilters"
      >
        <i class="pi pi-filter" aria-hidden="true" />Filter
        <span v-if="filterCount" class="rounded-full bg-primary px-2 text-xs text-primary-contrast">{{ filterCount }}</span>
        <i class="pi text-xs" :class="showFilters ? 'pi-chevron-up' : 'pi-chevron-down'" aria-hidden="true" />
      </button>
    </div>

    <m.div
      v-if="showFilters"
      id="tfilters"
      class="card mx-auto mt-3 grid max-w-3xl gap-3 p-4 sm:grid-cols-2"
      :initial="{ opacity: 0, y: -6 }"
      :animate="{ opacity: 1, y: 0 }"
    >
      <div class="flex flex-col gap-1.5 sm:col-span-2">
        <label for="fcat" class="text-xs font-medium uppercase tracking-wide text-surface-500">Kategorien (alle müssen passen)</label>
        <div class="flex flex-wrap items-center gap-2">
          <span
            v-for="c in filter.categories"
            :key="c"
            class="inline-flex items-center gap-1 rounded-full bg-primary-50 py-1 pl-3 pr-1 text-sm text-primary-700 dark:bg-primary-400/10 dark:text-primary-300"
          >
            {{ c }}
            <button
              type="button"
              class="grid size-6 place-items-center rounded-full hover:bg-primary-100 dark:hover:bg-primary-400/20"
              :aria-label="`Kategorie ${c} entfernen`"
              @click="setFilter({ cat: filter.categories!.filter((x) => x !== c) })"
            >
              <i class="pi pi-times text-[0.65rem]" aria-hidden="true" />
            </button>
          </span>
          <Select
            input-id="fcat"
            :options="categoryOptions"
            option-label="label"
            option-value="value"
            filter
            filter-placeholder="Kategorie suchen"
            placeholder="Kategorie hinzufügen"
            :model-value="null"
            class="min-w-56 flex-1"
            :disabled="filter.categories!.length >= 10"
            @update:model-value="(v: string) => v && setFilter({ cat: [...filter.categories!, v] })"
          />
        </div>
      </div>
      <div class="flex flex-col gap-1.5">
        <label for="fcompany" class="text-xs font-medium uppercase tracking-wide text-surface-500">Absender</label>
        <Select
          input-id="fcompany"
          :options="companyOptions"
          option-label="label"
          option-value="value"
          filter
          show-clear
          filter-placeholder="Absender suchen"
          placeholder="Alle Absender"
          :model-value="filter.company || null"
          @update:model-value="(v: string | null) => setFilter({ company: v ?? '' })"
        />
      </div>
      <div class="flex flex-col gap-1.5">
        <span id="fyears" class="text-xs font-medium uppercase tracking-wide text-surface-500">Erschienen</span>
        <div class="flex items-center gap-2" role="group" aria-labelledby="fyears">
          <Select
            :options="yearOptions"
            option-label="label"
            option-value="value"
            show-clear
            placeholder="ab"
            aria-label="ab Jahr"
            class="min-w-0 flex-1"
            :model-value="filter.yearFrom ? String(filter.yearFrom) : null"
            @update:model-value="(v: string | null) => setFilter({ from: v ?? '' })"
          />
          <span class="muted">–</span>
          <Select
            :options="yearOptions"
            option-label="label"
            option-value="value"
            show-clear
            placeholder="bis"
            aria-label="bis Jahr"
            class="min-w-0 flex-1"
            :model-value="filter.yearTo ? String(filter.yearTo) : null"
            @update:model-value="(v: string | null) => setFilter({ to: v ?? '' })"
          />
        </div>
      </div>
      <div v-if="filterCount" class="flex justify-end sm:col-span-2">
        <Button label="Filter zurücksetzen" icon="pi pi-filter-slash" size="small" text @click="clearFilters" />
      </div>
    </m.div>

    <div v-if="!searching" class="mx-auto mt-6 flex max-w-3xl flex-wrap justify-center gap-2">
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

  <section v-if="searching" class="mt-6" aria-labelledby="tresults-title">
    <h2 id="tresults-title" class="mb-4 text-sm" aria-live="polite">
      <span v-if="data" class="font-semibold">{{ data.results.length }} Vorlagen</span>
      <span v-else-if="loading" class="muted">Suche läuft …</span>
      <span v-if="data && q" class="muted"> für „{{ q }}“{{ data.visual ? ' · Text und Aussehen' : ' · nur Text' }}</span>
      <span v-else-if="data" class="muted"> mit ähnlichem Screenshot</span>
      <span v-if="data && filterCount" class="muted"> · {{ filterCount }} {{ filterCount === 1 ? 'Filter' : 'Filter' }} aktiv</span>
    </h2>

    <div v-if="error" class="card mx-auto max-w-lg p-8 text-center" role="alert">
      <span class="mx-auto grid size-12 place-items-center rounded-full bg-red-50 text-red-600 dark:bg-red-400/10 dark:text-red-300">
        <i class="pi pi-exclamation-triangle text-xl" aria-hidden="true" />
      </span>
      <p class="mt-4 font-medium">{{ error }}</p>
      <div class="mt-5 flex justify-center">
        <Button label="Erneut versuchen" icon="pi pi-refresh" @click="run" />
      </div>
    </div>

    <div v-else-if="data && !hits.length && !loading" class="mx-auto max-w-lg py-12 text-center">
      <span class="mx-auto grid size-14 place-items-center rounded-full bg-surface-100 text-surface-500 dark:bg-surface-800">
        <i class="pi pi-envelope text-2xl" aria-hidden="true" />
      </span>
      <p class="mt-4 text-lg font-semibold">Keine passenden Vorlagen</p>
      <p class="muted mt-1">{{ filterCount ? 'Lockere die Filter oder versuche' : 'Versuche' }} eine andere Beschreibung.</p>
    </div>

    <ul
      v-else
      class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3 2xl:grid-cols-4"
      :class="{ 'opacity-60 transition-opacity': loading && hits.length }"
    >
      <template v-if="loading && !hits.length">
        <li v-for="i in 8" :key="i" aria-hidden="true">
          <Skeleton height="26rem" border-radius="1rem" />
        </li>
      </template>
      <li v-for="(t, i) in hits" v-else :key="t.id">
        <TemplateCard :t="t" :index="i" @open="selected = t" />
      </li>
    </ul>

    <div v-if="canLoadMore && !error" class="mt-6 flex justify-center">
      <Button
        label="Mehr anzeigen"
        icon="pi pi-angle-down"
        severity="secondary"
        :loading="loading"
        @click="setQuery({ n: String(MAX) })"
      />
    </div>
  </section>

  <TemplateDrawer v-model="selected" />
</template>
