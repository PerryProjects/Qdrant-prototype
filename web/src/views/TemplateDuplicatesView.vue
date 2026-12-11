<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import Button from 'primevue/button'
import Skeleton from 'primevue/skeleton'
import TemplateCard from '../components/TemplateCard.vue'
import TemplateDrawer from '../components/TemplateDrawer.vue'
import TemplatesNav from '../components/TemplatesNav.vue'
import { templateDuplicates, type Template, type TemplateHit } from '../api'
import { errorText, isAbort } from '../http'
import { pct } from '../similarity'

const PAGE = 20

const groups = ref<TemplateHit[][] | null>(null)
const total = ref(0)
const loading = ref(false)
const error = ref('')
const selected = ref<Template | null>(null)
let controller: AbortController | null = null

async function load(more = false) {
  controller?.abort()
  const mine = (controller = new AbortController())
  loading.value = true
  error.value = ''
  try {
    const offset = more ? (groups.value?.length ?? 0) : 0
    const res = await templateDuplicates({ limit: PAGE, offset, signal: mine.signal })
    if (mine.signal.aborted) return
    const page = res.groups.map((g) => g.templates)
    groups.value = more ? [...(groups.value ?? []), ...page] : page
    total.value = res.total
  } catch (e) {
    if (!isAbort(e) && !mine.signal.aborted) error.value = errorText(e)
  } finally {
    if (controller === mine) loading.value = false
  }
}
onMounted(() => load())
onBeforeUnmount(() => controller?.abort())

const dateFormat = new Intl.DateTimeFormat('de-DE', { dateStyle: 'medium' })
const date = (iso?: string) => (iso ? dateFormat.format(new Date(iso)) : 'ohne Datum')
</script>

<template>
  <TemplatesNav />

  <section aria-labelledby="dups-title">
    <h1 id="dups-title" class="text-center text-2xl font-semibold tracking-tight sm:text-3xl">Doppelte Vorlagen</h1>
    <p class="muted mx-auto mt-2 max-w-2xl text-center text-pretty">
      Mails, die sich in Inhalt und Aussehen fast gleichen (ab 95 % ähnlich): dieselbe Mail mehrfach im Crawl oder
      Varianten davon. Die älteste steht vorn.
      <template v-if="groups"> {{ total.toLocaleString('de-DE') }} Gruppen.</template>
    </p>

    <div v-if="error" class="card mx-auto mt-8 max-w-lg p-8 text-center" role="alert">
      <p class="font-medium">{{ error }}</p>
      <div class="mt-5 flex justify-center"><Button label="Erneut versuchen" icon="pi pi-refresh" @click="load()" /></div>
    </div>

    <div v-else-if="groups && !groups.length" class="mx-auto mt-10 max-w-lg text-center">
      <p class="text-lg font-semibold">Keine Duplikate</p>
      <p class="muted mt-1">Entweder gibt es keine, oder <code>imgsearch templates analyse</code> lief noch nicht.</p>
    </div>

    <ol class="mt-8 flex flex-col gap-6">
      <template v-if="!groups">
        <li v-for="i in 3" :key="i" aria-hidden="true"><Skeleton height="16rem" border-radius="1rem" /></li>
      </template>
      <li v-for="(g, gi) in groups ?? []" v-else :key="g[0]?.id ?? gi" class="card p-4">
        <p class="mb-3 text-sm">
          <span class="font-semibold">{{ g.length }} Vorlagen</span>
          <span class="muted"> · {{ g[0]?.company }} · bis {{ pct(Math.max(...g.map((t) => t.score))) }} ähnlich</span>
        </p>
        <ul class="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5">
          <li v-for="(t, i) in g" :key="t.id" class="flex flex-col gap-1">
            <TemplateCard :t="t" :index="i" compact @open="selected = t">
              <p class="muted mt-auto pt-1 text-xs">{{ date(t.published_at) }}</p>
            </TemplateCard>
            <RouterLink
              v-if="i > 0"
              :to="{ name: 'templates-compare', params: { a: g[0]!.id, b: t.id } }"
              class="flex min-h-9 items-center justify-center gap-1.5 rounded-lg text-xs font-medium text-primary hover:bg-primary-50 dark:hover:bg-primary-400/10"
            >
              <i class="pi pi-arrow-right-arrow-left" aria-hidden="true" />Mit der ältesten vergleichen
            </RouterLink>
          </li>
        </ul>
      </li>
    </ol>

    <div v-if="groups && groups.length < total" class="mt-6 flex justify-center">
      <Button label="Mehr anzeigen" icon="pi pi-angle-down" severity="secondary" :loading="loading" @click="load(true)" />
    </div>
  </section>

  <TemplateDrawer v-model="selected" />
</template>
