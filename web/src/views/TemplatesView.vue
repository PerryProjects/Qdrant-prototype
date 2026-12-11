<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute, useRouter, type LocationQueryValue } from 'vue-router'
import { m } from 'motion-v'
import Button from 'primevue/button'
import Skeleton from 'primevue/skeleton'
import ToggleSwitch from 'primevue/toggleswitch'
import TemplateCard from '../components/TemplateCard.vue'
import TemplateDrawer from '../components/TemplateDrawer.vue'
import TemplatesNav from '../components/TemplatesNav.vue'
import { searchTemplates, type TemplateHit, type TemplateSearchResponse } from '../api'
import { errorText, isAbort } from '../http'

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

// The URL is the source of truth: ?q=, &text=1 (by text only), &n= (number of results).
const q = computed(() => str(route.query.q).trim())
const visual = computed(() => str(route.query.text) !== '1')
const limit = computed(() => Math.min(MAX, Math.max(PAGE, Number(str(route.query.n)) || PAGE)))

let controller: AbortController | null = null

async function run() {
  controller?.abort()
  error.value = ''
  if (!q.value) {
    data.value = null
    loading.value = false
    return
  }
  const mine = (controller = new AbortController())
  loading.value = true
  try {
    const res = await searchTemplates(q.value, { limit: limit.value, visual: visual.value, signal: mine.signal })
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
  () => [q.value, visual.value, limit.value],
  () => {
    if (route.name !== 'templates') return // leaving the page (exit animation still running)
    if (input.value.trim() !== q.value) input.value = q.value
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
  const query = { q: q.value, text: visual.value ? '' : '1', n: limit.value > PAGE ? String(limit.value) : '', ...next }
  router.replace({ query: Object.fromEntries(Object.entries(query).filter(([, v]) => v)) })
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
  <section :class="!q ? 'pt-[4vh] sm:pt-[10vh]' : ''">
    <m.div v-if="!q" class="mb-8 text-center" :initial="{ opacity: 0, y: 10 }" :animate="{ opacity: 1, y: 0 }">
      <h1 class="text-3xl font-semibold tracking-tight text-balance sm:text-5xl">E-Mail-Vorlagen finden</h1>
      <p class="muted mx-auto mt-3 max-w-xl text-pretty sm:text-lg">
        Beschreibe Anlass, Inhalt oder Aussehen einer Mail, auf Deutsch oder Englisch. Gesucht wird in einer gemeinsamen
        Bibliothek von Marketing-Mails.
      </p>
    </m.div>
    <h1 v-else class="sr-only">Vorlagen</h1>

    <form
      role="search"
      class="mx-auto max-w-3xl"
      :class="q ? 'sticky top-[calc(env(safe-area-inset-top)+4rem)] z-30 md:top-[calc(env(safe-area-inset-top)+5rem)]' : ''"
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
          class="h-14 w-full min-w-0 rounded-2xl bg-transparent pl-12 pr-12 text-base outline-none placeholder:text-surface-400 sm:h-16 sm:text-lg [&::-webkit-search-cancel-button]:hidden"
          :autofocus="!q"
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

    <div class="mx-auto mt-3 flex max-w-3xl items-center justify-center gap-3 text-sm">
      <ToggleSwitch v-model="visualModel" input-id="visual" />
      <label for="visual" class="cursor-pointer select-none">
        Auch nach Aussehen suchen
        <span class="muted">(Screenshots)</span>
      </label>
    </div>

    <div v-if="!q" class="mx-auto mt-6 flex max-w-3xl flex-wrap justify-center gap-2">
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

  <section v-if="q" class="mt-6" aria-labelledby="tresults-title">
    <h2 id="tresults-title" class="mb-4 text-sm" aria-live="polite">
      <span v-if="data" class="font-semibold">{{ data.results.length }} Vorlagen</span>
      <span v-else-if="loading" class="muted">Suche läuft …</span>
      <span v-if="data" class="muted"> für „{{ q }}“{{ data.visual ? ' · Text und Aussehen' : ' · nur Text' }}</span>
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
      <p class="muted mt-1">Versuche eine andere Beschreibung.</p>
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
