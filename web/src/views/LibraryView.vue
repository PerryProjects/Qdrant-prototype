<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { listImages, type ImageItem, type ImageStatus } from '../api'
import { errorText } from '../http'
import { formatBytes, formatDate } from '../format'
import StatusBadge, { type BadgeKind } from '../components/StatusBadge.vue'

const items = ref<ImageItem[]>([])
const cursor = ref('')
const loading = ref(false)
const loaded = ref(false)
const error = ref('')
let seq = 0

const statusText: Record<ImageStatus, [BadgeKind, string]> = {
  pending: ['pending', 'Wartet auf Indexierung'],
  indexed: ['indexed', 'Indexiert'],
  failed: ['failed', 'Fehlgeschlagen'],
}

async function load(reset: boolean) {
  const mine = ++seq
  loading.value = true
  error.value = ''
  try {
    const page = await listImages(reset ? '' : cursor.value)
    if (mine !== seq) return
    items.value = reset ? page.items : [...items.value, ...page.items]
    cursor.value = page.next_cursor ?? ''
    loaded.value = true
  } catch (e) {
    if (mine === seq) error.value = errorText(e)
  } finally {
    if (mine === seq) loading.value = false
  }
}

onMounted(() => load(true))
</script>

<template>
  <div class="row spread">
    <h1>Bibliothek</h1>
    <button type="button" class="secondary" :disabled="loading" @click="load(true)">Aktualisieren</button>
  </div>

  <div aria-live="polite" class="status">
    <p v-if="error" class="error">{{ error }}</p>
    <p v-else-if="loading && !items.length" class="muted">Lade Bilder …</p>
    <p v-else-if="loaded && !items.length">
      Noch keine Bilder vorhanden. <RouterLink :to="{ name: 'upload' }">Jetzt hochladen</RouterLink>
    </p>
  </div>

  <ul v-if="items.length" class="grid">
    <li v-for="img in items" :key="img.id" class="card tile">
      <a :href="img.url" target="_blank" rel="noopener">
        <img :src="img.url" :alt="img.filename" loading="lazy" />
      </a>
      <div class="tile-body">
        <span class="name">{{ img.filename }}</span>
        <StatusBadge :kind="statusText[img.status][0]" :label="statusText[img.status][1]" />
        <span v-if="img.error" class="error">{{ img.error }}</span>
        <span class="muted">{{ formatBytes(img.size_bytes) }} · {{ formatDate(img.created_at) }}</span>
      </div>
    </li>
  </ul>

  <p v-if="cursor" class="center">
    <button type="button" class="secondary" :disabled="loading" @click="load(false)">
      {{ loading ? 'Lade …' : 'Mehr laden' }}
    </button>
  </p>
</template>
