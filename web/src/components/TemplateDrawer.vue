<script lang="ts">
import { ref } from 'vue'
import type { Template } from '../api'

// The template marked for a comparison; shared by all pages, so one can be marked in a group and compared in the search.
const marked = ref<Template | null>(null)
</script>

<script setup lang="ts">
import { computed, onBeforeUnmount, watch } from 'vue'
import { useToast } from 'primevue/usetoast'
import Button from 'primevue/button'
import Drawer from 'primevue/drawer'
import Skeleton from 'primevue/skeleton'
import TemplateCard from './TemplateCard.vue'
import {
  compareTemplates,
  getTemplate,
  similarTemplates,
  type TemplateDetail,
  type TemplateHit,
  type TemplateSimilarity,
} from '../api'
import { errorText, isAbort } from '../http'

const model = defineModel<Template | null>({ required: true })
const toast = useToast()

// Opening a similar template inside the drawer pushes it; "Zurück" pops it.
const stack = ref<Template[]>([])
const current = computed(() => stack.value.at(-1) ?? null)
watch(
  model,
  (t) => {
    stack.value = t ? [t] : []
  },
  { immediate: true },
)

const open = computed({
  get: () => model.value !== null,
  set: (v: boolean) => {
    if (!v) model.value = null
  },
})

const detail = ref<TemplateDetail | null>(null)
const detailError = ref('')
const similar = ref<TemplateHit[] | null>(null)
const similarError = ref('')
const comparison = ref<TemplateSimilarity | null>(null)
let controller: AbortController | null = null

const root = ref<HTMLElement | null>(null)

watch(current, async (t) => {
  root.value?.closest('.p-drawer-content')?.scrollTo({ top: 0 }) // a new template starts at its top
  controller?.abort()
  detail.value = similar.value = null
  detailError.value = similarError.value = ''
  if (!t) return
  const mine = (controller = new AbortController())
  const [d, s] = await Promise.allSettled([getTemplate(t.id, mine.signal), similarTemplates(t.id, 12, mine.signal)])
  if (mine.signal.aborted) return
  if (d.status === 'fulfilled') detail.value = d.value
  else if (!isAbort(d.reason)) detailError.value = errorText(d.reason)
  if (s.status === 'fulfilled') similar.value = s.value.results
  else if (!isAbort(s.reason)) similarError.value = errorText(s.reason)
})
onBeforeUnmount(() => controller?.abort())

// The comparison with the marked template, when another one is shown.
watch(
  () => [current.value?.id, marked.value?.id],
  async ([id, other]) => {
    comparison.value = null
    if (!id || !other || id === other) return
    try {
      comparison.value = await compareTemplates(id, other)
    } catch (e) {
      if (!isAbort(e)) toast.add({ severity: 'error', summary: 'Vergleich fehlgeschlagen', detail: errorText(e), life: 4000 })
    }
  },
  { immediate: true },
)

const shown = computed<Template | TemplateDetail | null>(() => detail.value ?? current.value)
const isMarked = computed(() => marked.value?.id === current.value?.id)

function openSimilar(t: Template) {
  stack.value = [...stack.value, t]
}

const toggleMark = () => (marked.value = isMarked.value ? null : current.value)
const forget = () => (marked.value = null)
const back = () => (stack.value = stack.value.slice(0, -1))

async function copyText() {
  const d = detail.value
  if (!d) return
  const text = [`Betreff: ${d.subject}`, d.preheader && `Preheader: ${d.preheader}`, '', d.body].filter((l) => l !== '').join('\n')
  try {
    await navigator.clipboard.writeText(text)
    toast.add({ severity: 'success', summary: 'Kopiert', detail: 'Betreff, Preheader und Text sind in der Zwischenablage.', life: 2500 })
  } catch {
    toast.add({ severity: 'error', summary: 'Kopieren nicht möglich', detail: 'Der Browser erlaubt den Zugriff auf die Zwischenablage nicht.', life: 4000 })
  }
}

const dateFormat = new Intl.DateTimeFormat('de-DE', { dateStyle: 'medium' })
const date = (iso?: string) => (iso ? dateFormat.format(new Date(iso)) : '')
const num = (v: number) => v.toLocaleString('de-DE', { minimumFractionDigits: 2, maximumFractionDigits: 2 })
</script>

<template>
  <Drawer
    v-model:visible="open"
    position="right"
    :header="shown?.subject || 'Vorlage'"
    class="!w-full sm:!w-[min(46rem,94vw)]"
    :block-scroll="true"
  >
    <div v-if="shown" ref="root" class="flex flex-col gap-5">
      <div class="flex flex-wrap items-center gap-2">
        <Button v-if="stack.length > 1" label="Zurück" icon="pi pi-arrow-left" size="small" text @click="back" />
        <p class="muted text-sm">
          {{ shown.company }}<span v-if="shown.published_at"> · {{ date(shown.published_at) }}</span>
        </p>
        <Button
          :label="isMarked ? 'Zum Vergleich gemerkt' : 'Zum Vergleich merken'"
          :icon="isMarked ? 'pi pi-bookmark-fill' : 'pi pi-bookmark'"
          size="small"
          :severity="isMarked ? 'primary' : 'secondary'"
          :outlined="!isMarked"
          class="ml-auto"
          @click="toggleMark"
        />
      </div>
      <p v-if="shown.preheader" class="-mt-3 text-sm">{{ shown.preheader }}</p>

      <section
        v-if="marked && !isMarked"
        class="rounded-xl border border-primary-200 bg-primary-50/60 p-4 dark:border-primary-400/30 dark:bg-primary-400/10"
        aria-labelledby="cmp-title"
      >
        <div class="flex items-start gap-3">
          <div class="min-w-0 flex-1">
            <h3 id="cmp-title" class="text-sm font-semibold">Vergleich mit der gemerkten Vorlage</h3>
            <p class="muted truncate text-sm">{{ marked.company }} · {{ marked.subject }}</p>
          </div>
          <Button icon="pi pi-times" text rounded size="small" aria-label="Gemerkte Vorlage vergessen" @click="forget" />
        </div>
        <dl v-if="comparison" class="mt-3 grid grid-cols-3 gap-2 text-center">
          <div class="rounded-lg bg-white p-2 dark:bg-surface-900">
            <dt class="muted text-xs">Gesamt</dt>
            <dd class="text-lg font-semibold">{{ num(comparison.score) }}</dd>
          </div>
          <div class="rounded-lg bg-white p-2 dark:bg-surface-900">
            <dt class="muted text-xs">Inhalt</dt>
            <dd class="text-lg font-semibold">{{ num(comparison.text) }}</dd>
          </div>
          <div class="rounded-lg bg-white p-2 dark:bg-surface-900">
            <dt class="muted text-xs">Aussehen</dt>
            <dd class="text-lg font-semibold">{{ comparison.image === undefined ? '–' : num(comparison.image) }}</dd>
          </div>
        </dl>
        <Skeleton v-else height="4rem" class="mt-3" />
        <Button label="Gemerkte öffnen" icon="pi pi-external-link" size="small" text class="mt-2" @click="openSimilar(marked)" />
      </section>

      <div v-if="shown.categories.length || shown.tags.length" class="flex flex-wrap gap-1.5">
        <span
          v-for="c in shown.categories"
          :key="'c' + c"
          class="rounded-full bg-primary-50 px-2.5 py-0.5 text-xs text-primary-700 dark:bg-primary-400/10 dark:text-primary-300"
        >
          {{ c }}
        </span>
        <span
          v-for="t in shown.tags.slice(0, 12)"
          :key="'t' + t"
          class="rounded-full bg-surface-100 px-2.5 py-0.5 text-xs text-surface-700 dark:bg-surface-800 dark:text-surface-300"
        >
          {{ t }}
        </span>
      </div>

      <dl v-if="shown.summary || shown.first_cta || detail?.target_audience" class="grid gap-3 text-sm">
        <div v-if="shown.summary">
          <dt class="muted text-xs font-medium uppercase tracking-wide">Zusammenfassung</dt>
          <dd class="mt-0.5">{{ shown.summary }}</dd>
        </div>
        <div v-if="shown.first_cta">
          <dt class="muted text-xs font-medium uppercase tracking-wide">Erster Call to Action</dt>
          <dd class="mt-0.5">{{ shown.first_cta }}</dd>
        </div>
        <div v-if="detail?.target_audience && detail.target_audience !== 'Unknown'">
          <dt class="muted text-xs font-medium uppercase tracking-wide">Zielgruppe</dt>
          <dd class="mt-0.5">{{ detail.target_audience }}</dd>
        </div>
      </dl>


      <a
        v-if="detail?.screenshot_url"
        :href="detail.screenshot_url"
        target="_blank"
        rel="noopener"
        class="block relative max-h-[60vh] overflow-hidden rounded-xl ring-1 ring-surface-200 dark:ring-surface-700"
        title="Screenshot in voller Größe öffnen"
      >
        <img :src="detail.screenshot_url" alt="Screenshot der E-Mail" class="w-full" loading="lazy" />
        <span class="absolute inset-x-0 bottom-0 bg-gradient-to-t from-black/60 to-transparent p-3 pt-10 text-center text-sm font-medium text-white">
          <i class="pi pi-external-link mr-1" aria-hidden="true" />Ganzen Screenshot öffnen
        </span>
      </a>

      <section aria-labelledby="similar-title">
        <h3 id="similar-title" class="font-semibold">Ähnliche Vorlagen</h3>
        <p class="muted mb-3 text-xs">
          Ähnlichkeit = Mittel aus Inhalt (Text) und Aussehen (oberer Teil des Screenshots), 1 = gleich. Richtwerte aus
          der Bibliothek: ab 0,95 meist dieselbe Mail oder eine Variante davon, ab 0,85 oft dieselbe Marke und Machart.
        </p>
        <p v-if="similarError" class="text-sm text-red-600 dark:text-red-300" role="alert">{{ similarError }}</p>
        <div v-else-if="!similar" class="grid grid-cols-2 gap-3 sm:grid-cols-3" aria-hidden="true">
          <Skeleton v-for="i in 6" :key="i" height="12rem" border-radius="1rem" />
        </div>
        <p v-else-if="!similar.length" class="muted text-sm">Keine ähnlichen Vorlagen gefunden.</p>
        <ul v-else class="grid grid-cols-2 gap-3 sm:grid-cols-3">
          <li v-for="(s, i) in similar" :key="s.id">
            <TemplateCard :t="s" :index="i" compact @open="openSimilar(s)">
              <p v-if="s.similarity" class="mt-auto pt-1 text-xs">
                <span class="font-semibold">{{ num(s.similarity.score) }}</span>
                <span class="muted">
                  · Inhalt {{ num(s.similarity.text) }}<template v-if="s.similarity.image !== undefined">
                    · Aussehen {{ num(s.similarity.image) }}</template
                  >
                </span>
              </p>
            </TemplateCard>
          </li>
        </ul>
      </section>

      <section aria-labelledby="body-title">
        <div class="mb-2 flex items-center gap-2">
          <h3 id="body-title" class="font-semibold">Text der Mail</h3>
          <Button v-if="detail" label="Kopieren" icon="pi pi-copy" size="small" text class="ml-auto" @click="copyText" />
        </div>
        <p v-if="detailError" class="text-sm text-red-600 dark:text-red-300" role="alert">{{ detailError }}</p>
        <div v-else-if="!detail" class="flex flex-col gap-2" aria-hidden="true">
          <Skeleton v-for="i in 5" :key="i" height="0.9rem" />
        </div>
        <p v-else class="whitespace-pre-line text-sm leading-relaxed">{{ detail.body || '(kein Text)' }}</p>
      </section>
    </div>
  </Drawer>
</template>
