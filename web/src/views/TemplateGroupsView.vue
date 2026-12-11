<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { m } from 'motion-v'
import Button from 'primevue/button'
import Skeleton from 'primevue/skeleton'
import TemplateCard from '../components/TemplateCard.vue'
import TemplateDrawer from '../components/TemplateDrawer.vue'
import TemplatesNav from '../components/TemplatesNav.vue'
import { templateGroup, templateGroups, type Template, type TemplateGroup, type TemplateHit } from '../api'
import { errorText, isAbort } from '../http'

const PAGE = 24

const route = useRoute()
const groupId = computed(() => Number(route.params.id) || 0)

const groups = ref<TemplateGroup[] | null>(null)
const members = ref<TemplateHit[]>([])
const total = ref(0)
const loading = ref(false)
const error = ref('')
const selected = ref<Template | null>(null)
let controller: AbortController | null = null

const group = computed(() => groups.value?.find((g) => g.id === groupId.value))

async function load(more = false) {
  controller?.abort()
  const mine = (controller = new AbortController())
  loading.value = true
  error.value = ''
  try {
    if (!groups.value) groups.value = (await templateGroups(mine.signal)).groups
    if (groupId.value) {
      const page = await templateGroup(groupId.value, { limit: PAGE, offset: more ? members.value.length : 0, signal: mine.signal })
      if (mine.signal.aborted) return
      members.value = more ? [...members.value, ...page.results] : page.results
      total.value = page.total
    }
  } catch (e) {
    if (!isAbort(e) && !mine.signal.aborted) error.value = errorText(e)
  } finally {
    if (controller === mine) loading.value = false
  }
}

watch(
  groupId,
  () => {
    if (route.name !== 'templates-groups') return // leaving the page
    members.value = []
    load()
  },
  { immediate: true },
)
onBeforeUnmount(() => controller?.abort())

const num = (v: number) => v.toLocaleString('de-DE')
</script>

<template>
  <TemplatesNav />

  <div v-if="error" class="card mx-auto max-w-lg p-8 text-center" role="alert">
    <p class="font-medium">{{ error }}</p>
    <div class="mt-5 flex justify-center"><Button label="Erneut versuchen" icon="pi pi-refresh" @click="load()" /></div>
  </div>

  <!-- one group -->
  <section v-else-if="groupId" aria-labelledby="group-title">
    <RouterLink :to="{ name: 'templates-groups' }" class="muted inline-flex min-h-11 items-center gap-2 text-sm hover:text-primary">
      <i class="pi pi-arrow-left" aria-hidden="true" />Alle Gruppen
    </RouterLink>
    <h1 id="group-title" class="mt-1 text-2xl font-semibold tracking-tight">{{ group?.label ?? `Gruppe ${groupId}` }}</h1>
    <p class="muted mt-1 text-sm">{{ num(total) }} Vorlagen, die typischsten zuerst</p>

    <ul class="mt-5 grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3 2xl:grid-cols-4">
      <template v-if="loading && !members.length">
        <li v-for="i in 8" :key="i" aria-hidden="true"><Skeleton height="26rem" border-radius="1rem" /></li>
      </template>
      <li v-for="(t, i) in members" v-else :key="t.id">
        <TemplateCard :t="t" :index="i % PAGE" @open="selected = t" />
      </li>
    </ul>
    <div v-if="members.length && members.length < total" class="mt-6 flex justify-center">
      <Button label="Mehr anzeigen" icon="pi pi-angle-down" severity="secondary" :loading="loading" @click="load(true)" />
    </div>
  </section>

  <!-- all groups -->
  <section v-else aria-labelledby="groups-title">
    <h1 id="groups-title" class="text-center text-2xl font-semibold tracking-tight sm:text-3xl">Gruppen ähnlicher Vorlagen</h1>
    <p class="muted mx-auto mt-2 max-w-2xl text-center text-pretty">
      Die Bibliothek, automatisch nach Inhalt und Aussehen gruppiert. Benannt ist jede Gruppe nach den Kategorien, die in
      ihr deutlich häufiger vorkommen als im Rest.
    </p>

    <div v-if="groups && !groups.length" class="mx-auto mt-10 max-w-lg text-center">
      <p class="text-lg font-semibold">Noch keine Gruppen</p>
      <p class="muted mt-1">Die Analyse läuft erst nach <code>imgsearch templates analyse</code>.</p>
    </div>

    <ul class="mt-8 grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3">
      <template v-if="!groups">
        <li v-for="i in 9" :key="i" aria-hidden="true"><Skeleton height="20rem" border-radius="1rem" /></li>
      </template>
      <li v-for="(g, i) in groups ?? []" v-else :key="g.id">
        <m.div :initial="{ opacity: 0, y: 14 }" :animate="{ opacity: 1, y: 0 }" :transition="{ delay: Math.min(i, 12) * 0.03 }">
          <RouterLink
            :to="{ name: 'templates-groups', params: { id: g.id } }"
            class="card group block overflow-hidden transition-shadow hover:shadow-lg"
          >
            <div class="grid grid-cols-2 gap-px bg-surface-200 dark:bg-surface-700" aria-hidden="true">
              <div v-for="e in g.examples" :key="e.id" class="aspect-[4/3] overflow-hidden bg-surface-100 dark:bg-surface-800">
                <img
                  v-if="e.screenshot_url"
                  :src="e.screenshot_url"
                  alt=""
                  loading="lazy"
                  class="size-full object-cover object-top transition-transform duration-500 group-hover:scale-[1.03]"
                />
              </div>
            </div>
            <div class="p-4">
              <p class="font-semibold leading-snug">{{ g.label }}</p>
              <p class="muted mt-0.5 text-sm">{{ num(g.size) }} Vorlagen</p>
            </div>
          </RouterLink>
        </m.div>
      </li>
    </ul>
  </section>

  <TemplateDrawer v-model="selected" />
</template>
