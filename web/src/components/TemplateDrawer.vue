<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useToast } from 'primevue/usetoast'
import Button from 'primevue/button'
import Drawer from 'primevue/drawer'
import Skeleton from 'primevue/skeleton'
import TemplateCard from './TemplateCard.vue'
import BoardButtons from './BoardButtons.vue'
import { getTemplate, similarTemplates, type Template, type TemplateDetail, type TemplateHit } from '../api'
import { errorText, isAbort } from '../http'
import { pct, rating } from '../similarity'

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

const shown = computed<Template | TemplateDetail | null>(() => detail.value ?? current.value)

function openSimilar(t: Template) {
  stack.value = [...stack.value, t]
}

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
        <BoardButtons kind="template" :id="shown.id" class="ml-auto" />
      </div>
      <p v-if="shown.preheader" class="-mt-3 text-sm">{{ shown.preheader }}</p>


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
          Mittel aus Inhalt (Text) und Aussehen (oberer Teil des Screenshots). Zwei beliebige Mails kommen auf etwa 46 %.
          „Vergleichen“ zeigt beide nebeneinander.
        </p>
        <p v-if="similarError" class="text-sm text-red-600 dark:text-red-300" role="alert">{{ similarError }}</p>
        <div v-else-if="!similar" class="grid grid-cols-2 gap-3 sm:grid-cols-3" aria-hidden="true">
          <Skeleton v-for="i in 6" :key="i" height="12rem" border-radius="1rem" />
        </div>
        <p v-else-if="!similar.length" class="muted text-sm">Keine ähnlichen Vorlagen gefunden.</p>
        <ul v-else class="grid grid-cols-2 gap-3 sm:grid-cols-3">
          <li v-for="(s, i) in similar" :key="s.id" class="flex flex-col gap-1">
            <TemplateCard :t="s" :index="i" compact :actions="false" @open="openSimilar(s)">
              <p v-if="s.similarity" class="mt-auto flex flex-wrap items-center gap-1.5 pt-1 text-xs">
                <span class="font-semibold">{{ pct(s.similarity.score) }}</span>
                <span class="rounded-full px-2 py-0.5" :class="rating(s.similarity.score).tone">{{ rating(s.similarity.score).label }}</span>
              </p>
            </TemplateCard>
            <RouterLink
              :to="{ name: 'templates-compare', params: { a: current!.id, b: s.id } }"
              class="flex min-h-9 items-center justify-center gap-1.5 rounded-lg text-xs font-medium text-primary hover:bg-primary-50 dark:hover:bg-primary-400/10"
            >
              <i class="pi pi-arrow-right-arrow-left" aria-hidden="true" />Vergleichen
            </RouterLink>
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
