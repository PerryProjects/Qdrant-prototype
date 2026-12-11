<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { useIntersectionObserver } from '@vueuse/core'
import { useToast } from 'primevue/usetoast'
import Button from 'primevue/button'
import { listImages, type ImageItem } from '../api'
import { errorText } from '../http'
import ImageGrid, { type GridItem } from '../components/ImageGrid.vue'
import Lightbox from '../components/Lightbox.vue'

const router = useRouter()
const toast = useToast()
const items = ref<ImageItem[]>([])
const cursor = ref('')
const loading = ref(false)
const loaded = ref(false)
const error = ref('')
const open = ref<number | null>(null)
const sentinel = ref<HTMLElement | null>(null)
let seq = 0

async function load(reset: boolean) {
  if (!reset && (loading.value || !cursor.value)) return
  const mine = ++seq
  loading.value = true
  error.value = ''
  try {
    const page = await listImages(reset ? '' : cursor.value, 30)
    if (mine !== seq) return
    items.value = reset ? page.items : [...items.value, ...page.items]
    cursor.value = page.next_cursor ?? ''
    loaded.value = true
    // The observer only fires on changes; if the sentinel is still in reach, keep loading.
    requestAnimationFrame(() => {
      const top = sentinel.value?.getBoundingClientRect().top
      if (top !== undefined && top < innerHeight + 800) load(false)
    })
  } catch (e) {
    if (mine !== seq) return
    error.value = errorText(e)
    if (items.value.length) toast.add({ severity: 'error', summary: 'Laden fehlgeschlagen', detail: error.value, life: 5000 })
  } finally {
    if (mine === seq) loading.value = false
  }
}

// Infinite scroll: load the next page well before the end is visible.
useIntersectionObserver(sentinel, ([entry]) => entry?.isIntersecting && !error.value && load(false), {
  rootMargin: '800px 0px',
})

onMounted(() => load(true))

function showSimilar(item: GridItem) {
  router.push({ name: 'search', query: { similar: item.id } })
}
</script>

<template>
  <div class="mb-5 flex items-end justify-between gap-3">
    <div>
      <h1 class="page-title">Bibliothek</h1>
      <p class="muted mt-1 text-sm" aria-live="polite">
        <template v-if="loaded">{{ items.length }}{{ cursor ? '+' : '' }} {{ items.length === 1 ? 'Bild' : 'Bilder' }}</template>
        <template v-else>&nbsp;</template>
      </p>
    </div>
    <div class="flex gap-2">
      <Button
        icon="pi pi-refresh"
        severity="secondary"
        rounded
        text
        aria-label="Aktualisieren"
        title="Aktualisieren"
        class="!size-11"
        :loading="loading && !items.length"
        @click="load(true)"
      />
      <Button label="Hochladen" icon="pi pi-plus" rounded class="!min-h-11" @click="router.push({ name: 'upload' })" />
    </div>
  </div>

  <div v-if="error && !items.length" class="card mx-auto max-w-lg p-8 text-center" role="alert">
    <p class="font-medium">{{ error }}</p>
    <Button class="mt-4" label="Erneut versuchen" icon="pi pi-refresh" @click="load(true)" />
  </div>

  <div v-else-if="loaded && !items.length" class="mx-auto max-w-lg py-16 text-center">
    <span class="mx-auto grid size-14 place-items-center rounded-full bg-surface-100 text-surface-500 dark:bg-surface-800">
      <i class="pi pi-images text-2xl" aria-hidden="true" />
    </span>
    <p class="mt-4 text-lg font-semibold">Noch keine Bilder</p>
    <p class="muted mt-1">Lade deine ersten Bilder hoch, danach kannst du sie mit Worten finden.</p>
    <Button class="mt-5" label="Bilder hochladen" icon="pi pi-cloud-upload" @click="router.push({ name: 'upload' })" />
  </div>

  <ImageGrid v-else :items="items" :loading="loading" show-status boardable @open="open = $event" />

  <div ref="sentinel" class="flex min-h-20 items-center justify-center py-6">
    <i v-if="loading && items.length" class="pi pi-spin pi-spinner text-xl text-surface-400" aria-label="Lade weitere Bilder" />
    <Button
      v-else-if="error && items.length"
      label="Weitere Bilder laden"
      icon="pi pi-refresh"
      severity="secondary"
      @click="error = '', load(false)"
    />
    <p v-else-if="loaded && !cursor && items.length > 30" class="muted text-sm">Das waren alle Bilder.</p>
  </div>

  <Lightbox v-model:index="open" :items="items" context="library" :has-more="!!cursor" @end="load(false)" @similar="showSimilar" />
</template>
