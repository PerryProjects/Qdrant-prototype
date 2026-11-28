<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { m } from 'motion-v'
import { useConfirm } from 'primevue/useconfirm'
import { useToast } from 'primevue/usetoast'
import Button from 'primevue/button'
import Skeleton from 'primevue/skeleton'
import { adminStats, reindex, type Stats } from '../api'
import { errorText } from '../http'
import CountUp from '../components/CountUp.vue'

const confirm = useConfirm()
const toast = useToast()
const stats = ref<Stats | null>(null)
const busy = ref(false)
const error = ref('')

const cards = computed(() => [
  { key: 'indexed', label: 'Indexiert', icon: 'pi pi-check-circle', tone: 'text-emerald-600 bg-emerald-50 dark:text-emerald-300 dark:bg-emerald-400/10' },
  { key: 'pending', label: 'Wartend', icon: 'pi pi-clock', tone: 'text-amber-600 bg-amber-50 dark:text-amber-300 dark:bg-amber-400/10' },
  { key: 'failed', label: 'Fehlgeschlagen', icon: 'pi pi-times-circle', tone: 'text-red-600 bg-red-50 dark:text-red-300 dark:bg-red-400/10' },
] as const)
const total = computed(() => (stats.value ? stats.value.indexed + stats.value.pending + stats.value.failed : 0))

async function loadStats() {
  busy.value = true
  error.value = ''
  try {
    stats.value = await adminStats()
  } catch (e) {
    error.value = errorText(e)
  } finally {
    busy.value = false
  }
}

function startReindex(scope: 'unindexed' | 'all') {
  const all = scope === 'all'
  confirm.require({
    header: all ? 'Alle Bilder neu indexieren?' : 'Nicht indexierte Bilder indexieren?',
    message: all
      ? `Alle ${total.value.toLocaleString('de-DE')} Bilder werden erneut verarbeitet. Das kann lange dauern und belastet den Embedding-Dienst.`
      : 'Wartende und fehlgeschlagene Bilder werden erneut zur Indexierung eingeplant.',
    icon: all ? 'pi pi-exclamation-triangle' : 'pi pi-info-circle',
    acceptProps: { label: all ? 'Alle neu indexieren' : 'Einplanen', severity: all ? 'danger' : 'primary' },
    rejectProps: { label: 'Abbrechen', severity: 'secondary', outlined: true },
    accept: async () => {
      busy.value = true
      try {
        const r = await reindex(scope)
        toast.add({
          severity: 'success',
          summary: 'Indexierung eingeplant',
          detail: `${r.enqueued.toLocaleString('de-DE')} ${r.enqueued === 1 ? 'Bild' : 'Bilder'} (${all ? 'alle' : 'nicht indexierte'}).`,
          life: 5000,
        })
        stats.value = await adminStats()
      } catch (e) {
        toast.add({ severity: 'error', summary: 'Neuindexierung fehlgeschlagen', detail: errorText(e), life: 6000 })
      } finally {
        busy.value = false
      }
    },
  })
}

onMounted(loadStats)
</script>

<template>
  <div class="mb-6 flex items-end justify-between gap-3">
    <div>
      <h1 class="page-title">Administration</h1>
      <p class="muted mt-1 text-sm">Indexierungsstand aller Bilder</p>
    </div>
    <Button
      icon="pi pi-refresh"
      severity="secondary"
      text
      rounded
      class="!size-11"
      aria-label="Statistik aktualisieren"
      title="Aktualisieren"
      :loading="busy"
      @click="loadStats"
    />
  </div>

  <div v-if="error" class="card mb-6 p-6 text-center" role="alert">
    <p class="font-medium">{{ error }}</p>
    <Button class="mt-4" label="Erneut versuchen" icon="pi pi-refresh" @click="loadStats" />
  </div>

  <dl class="grid grid-cols-1 gap-3 sm:grid-cols-3 sm:gap-4">
    <m.div
      v-for="(c, i) in cards"
      :key="c.key"
      class="card flex items-center gap-4 p-5 sm:flex-col sm:items-start"
      :initial="{ opacity: 0, y: 12 }"
      :animate="{ opacity: 1, y: 0 }"
      :transition="{ delay: i * 0.06, duration: 0.35 }"
    >
      <span class="grid size-11 shrink-0 place-items-center rounded-xl" :class="c.tone">
        <i :class="c.icon" class="text-lg" aria-hidden="true" />
      </span>
      <div>
        <dt class="muted text-sm">{{ c.label }}</dt>
        <dd class="mt-0.5 text-3xl font-semibold tracking-tight sm:text-4xl">
          <CountUp v-if="stats" :value="stats[c.key]" />
          <Skeleton v-else width="4rem" height="2.25rem" />
        </dd>
      </div>
    </m.div>
  </dl>

  <div v-if="stats && total" class="card mt-4 p-5">
    <div class="flex justify-between text-sm">
      <span class="font-medium">Fortschritt</span>
      <span class="muted tabular-nums">{{ Math.round((stats.indexed / total) * 100) }} % indexiert</span>
    </div>
    <div class="mt-3 flex h-2.5 overflow-hidden rounded-full bg-surface-100 dark:bg-surface-800" aria-hidden="true">
      <m.div class="bg-emerald-500" :initial="{ width: 0 }" :animate="{ width: `${(stats.indexed / total) * 100}%` }" :transition="{ duration: 0.9 }" />
      <m.div class="bg-amber-400" :initial="{ width: 0 }" :animate="{ width: `${(stats.pending / total) * 100}%` }" :transition="{ duration: 0.9 }" />
      <m.div class="bg-red-500" :initial="{ width: 0 }" :animate="{ width: `${(stats.failed / total) * 100}%` }" :transition="{ duration: 0.9 }" />
    </div>
  </div>

  <section class="card mt-6 p-5" aria-labelledby="reindex-title">
    <h2 id="reindex-title" class="font-semibold">Neu indexieren</h2>
    <p class="muted mt-1 text-sm">
      Nötig nach einem Modellwechsel oder wenn Bilder hängen geblieben sind. Die Arbeit läuft im Hintergrund.
    </p>
    <div class="mt-4 flex flex-col gap-2 sm:flex-row">
      <Button label="Nicht indexierte" icon="pi pi-play" rounded class="!min-h-11" :disabled="busy" @click="startReindex('unindexed')" />
      <Button
        label="Alle"
        icon="pi pi-replay"
        severity="danger"
        outlined
        rounded
        class="!min-h-11"
        :disabled="busy"
        @click="startReindex('all')"
      />
    </div>
  </section>
</template>
