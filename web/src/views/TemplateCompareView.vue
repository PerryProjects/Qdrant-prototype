<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import Button from 'primevue/button'
import Skeleton from 'primevue/skeleton'
import TemplatesNav from '../components/TemplatesNav.vue'
import {
  compareTemplates,
  getTemplate,
  similarTemplates,
  type TemplateDetail,
  type TemplateHit,
  type TemplateSimilarity,
} from '../api'
import { errorText, isAbort } from '../http'
import { pct, rating, UNRELATED } from '../similarity'

const route = useRoute()
const router = useRouter()
const a = computed(() => String(route.params.a ?? ''))
const b = computed(() => String(route.params.b ?? ''))

const left = ref<TemplateDetail | null>(null)
const right = ref<TemplateDetail | null>(null)
const score = ref<TemplateSimilarity | null>(null)
const others = ref<TemplateHit[] | null>(null)
const error = ref('')
let controller: AbortController | null = null

async function load() {
  controller?.abort()
  const mine = (controller = new AbortController())
  error.value = ''
  score.value = null
  if (left.value?.id !== a.value) left.value = others.value = null
  if (right.value?.id !== b.value) right.value = null
  try {
    const [l, r, s, o] = await Promise.all([
      left.value ?? getTemplate(a.value, mine.signal),
      right.value ?? getTemplate(b.value, mine.signal),
      compareTemplates(a.value, b.value, mine.signal),
      others.value ? { results: others.value } : similarTemplates(a.value, 12, mine.signal),
    ])
    if (mine.signal.aborted) return
    left.value = l
    right.value = r
    score.value = s
    others.value = o.results
  } catch (e) {
    if (!isAbort(e) && !mine.signal.aborted) error.value = errorText(e)
  }
}

watch(
  () => [a.value, b.value],
  () => {
    if (route.name === 'templates-compare') load()
  },
  { immediate: true },
)
onBeforeUnmount(() => controller?.abort())

const rows = computed(() => {
  const s = score.value
  if (!s) return []
  return [
    { label: 'Inhalt', hint: 'Betreff, Text, Kategorien', value: s.text },
    { label: 'Aussehen', hint: 'oberer Teil des Screenshots', value: s.image },
  ]
})

const swap = () => router.replace({ name: 'templates-compare', params: { a: b.value, b: a.value } })
const pick = (id: string) => router.replace({ name: 'templates-compare', params: { a: a.value, b: id } })
const back = () => (window.history.state?.back ? router.back() : router.push({ name: 'templates' }))

const dateFormat = new Intl.DateTimeFormat('de-DE', { dateStyle: 'medium' })
const date = (iso?: string) => (iso ? dateFormat.format(new Date(iso)) : '')
</script>

<template>
  <TemplatesNav />

  <section aria-labelledby="cmp-title">
    <div class="flex flex-wrap items-center gap-2">
      <Button label="Zurück" icon="pi pi-arrow-left" text size="small" @click="back" />
      <h1 id="cmp-title" class="sr-only">Vorlagen vergleichen</h1>
      <Button label="Seiten tauschen" icon="pi pi-arrow-right-arrow-left" text size="small" class="ml-auto" @click="swap" />
    </div>

    <div v-if="error" class="card mx-auto mt-6 max-w-lg p-8 text-center" role="alert">
      <p class="font-medium">{{ error }}</p>
      <div class="mt-5 flex justify-center"><Button label="Erneut versuchen" icon="pi pi-refresh" @click="load" /></div>
    </div>

    <template v-else>
      <!-- the verdict -->
      <div class="card mt-3 p-5 sm:p-6">
        <div v-if="score" class="flex flex-col gap-5 sm:flex-row sm:items-center">
          <div class="text-center sm:w-56 sm:shrink-0 sm:text-left">
            <p class="text-5xl font-semibold tracking-tight">{{ pct(score.score) }}</p>
            <span class="mt-2 inline-block rounded-full px-3 py-1 text-sm font-medium" :class="rating(score.score).tone">
              {{ rating(score.score).label }}
            </span>
          </div>
          <dl class="flex flex-1 flex-col gap-3">
            <div v-for="r in rows" :key="r.label">
              <div class="flex items-baseline justify-between text-sm">
                <dt>
                  <span class="font-medium">{{ r.label }}</span> <span class="muted text-xs">{{ r.hint }}</span>
                </dt>
                <dd class="font-semibold">{{ r.value === undefined ? 'kein Screenshot' : pct(r.value) }}</dd>
              </div>
              <div class="relative mt-1 h-2.5 rounded-full bg-surface-200 dark:bg-surface-700" aria-hidden="true">
                <div
                  v-if="r.value !== undefined"
                  class="h-full rounded-full bg-primary transition-[width] duration-500"
                  :style="{ width: `${Math.max(0, r.value) * 100}%` }"
                />
                <span
                  class="absolute -top-1 h-4 w-0.5 rounded bg-surface-500"
                  :style="{ left: `${UNRELATED * 100}%` }"
                  title="So ähnlich sind sich zwei zufällige Mails im Mittel"
                />
              </div>
            </div>
            <p class="muted text-xs">
              Der Strich markiert {{ pct(UNRELATED) }}: so ähnlich sind sich zwei beliebige Mails der Bibliothek im Mittel.
              Ab 85 % meist gleiche Marke und Machart, ab 95 % dieselbe Mail oder eine Variante.
            </p>
          </dl>
        </div>
        <Skeleton v-else height="7rem" />
      </div>

      <!-- side by side -->
      <div class="mt-5 grid grid-cols-2 gap-3 sm:gap-5">
        <article v-for="(t, i) in [left, right]" :key="i" class="card min-w-0 overflow-hidden">
          <template v-if="t">
            <div class="p-3 sm:p-4">
              <p class="muted truncate text-xs font-medium uppercase tracking-wide">
                {{ t.company }}<span v-if="t.published_at" class="normal-case"> · {{ date(t.published_at) }}</span>
              </p>
              <p class="mt-1 line-clamp-3 text-sm font-semibold leading-snug sm:text-base">{{ t.subject || '(ohne Betreff)' }}</p>
              <p v-if="t.preheader" class="muted mt-1 line-clamp-2 text-xs sm:text-sm">{{ t.preheader }}</p>
              <div v-if="t.categories.length" class="mt-2 hidden flex-wrap gap-1 sm:flex">
                <span
                  v-for="c in t.categories.slice(0, 4)"
                  :key="c"
                  class="rounded-full bg-surface-100 px-2 py-0.5 text-xs text-surface-700 dark:bg-surface-800 dark:text-surface-300"
                >
                  {{ c }}
                </span>
              </div>
            </div>
            <a
              v-if="t.screenshot_url"
              :href="t.screenshot_url"
              target="_blank"
              rel="noopener"
              class="block max-h-[75vh] overflow-y-auto border-t border-surface-200 dark:border-surface-700"
              title="Screenshot in voller Größe öffnen"
            >
              <img :src="t.screenshot_url" :alt="`Screenshot: ${t.subject}`" class="w-full" />
            </a>
            <p v-else class="muted border-t border-surface-200 p-6 text-center text-sm dark:border-surface-700">Kein Screenshot</p>
          </template>
          <Skeleton v-else height="30rem" />
        </article>
      </div>

      <!-- pick another one -->
      <section v-if="others?.length" class="mt-8" aria-labelledby="others-title">
        <h2 id="others-title" class="font-semibold">Links mit einer anderen vergleichen</h2>
        <p class="muted mb-3 text-sm">Die ähnlichsten Vorlagen zur linken; ein Klick setzt sie rechts ein.</p>
        <ul class="flex snap-x gap-3 overflow-x-auto pb-2">
          <li v-for="o in others" :key="o.id" class="w-40 shrink-0 snap-start sm:w-48">
            <button
              type="button"
              class="card group block w-full overflow-hidden text-left transition-shadow hover:shadow-lg"
              :class="{ 'ring-2 ring-primary': o.id === b }"
              :aria-pressed="o.id === b"
              @click="pick(o.id)"
            >
              <div class="aspect-[4/3] overflow-hidden bg-surface-100 dark:bg-surface-800">
                <img v-if="o.screenshot_url" :src="o.screenshot_url" alt="" loading="lazy" class="size-full object-cover object-top" />
              </div>
              <div class="p-2.5">
                <p class="muted truncate text-xs">{{ o.company }}</p>
                <p class="line-clamp-2 text-xs font-semibold leading-snug">{{ o.subject }}</p>
                <p v-if="o.similarity" class="mt-1 text-xs">
                  <span class="font-semibold">{{ pct(o.similarity.score) }}</span>
                  <span class="muted"> · {{ rating(o.similarity.score).label }}</span>
                </p>
              </div>
            </button>
          </li>
        </ul>
      </section>
    </template>
  </section>
</template>
