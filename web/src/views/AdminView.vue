<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { adminStats, reindex, type Stats } from '../api'
import { errorText } from '../http'

const stats = ref<Stats | null>(null)
const busy = ref(false)
const error = ref('')
const info = ref('')

async function run(action: () => Promise<void>) {
  busy.value = true
  error.value = ''
  try {
    await action()
  } catch (e) {
    error.value = errorText(e)
  } finally {
    busy.value = false
  }
}

const loadStats = () => run(async () => void (stats.value = await adminStats()))

function startReindex(scope: 'unindexed' | 'all') {
  if (scope === 'all' && !confirm('Wirklich alle Bilder neu indexieren? Das kann lange dauern.')) return
  info.value = ''
  return run(async () => {
    const r = await reindex(scope)
    info.value = `${r.enqueued} ${r.enqueued === 1 ? 'Bild' : 'Bilder'} zur Indexierung eingeplant (${
      scope === 'all' ? 'alle' : 'nicht indexierte'
    }).`
    stats.value = await adminStats()
  })
}

onMounted(loadStats)
</script>

<template>
  <div class="row spread">
    <h1>Administration</h1>
    <button type="button" class="secondary" :disabled="busy" @click="loadStats">Aktualisieren</button>
  </div>

  <dl v-if="stats" class="stats">
    <div class="card"><dt>Wartend</dt><dd>{{ stats.pending }}</dd></div>
    <div class="card"><dt>Indexiert</dt><dd>{{ stats.indexed }}</dd></div>
    <div class="card"><dt>Fehlgeschlagen</dt><dd>{{ stats.failed }}</dd></div>
  </dl>

  <div class="row actions">
    <button type="button" :disabled="busy" @click="startReindex('unindexed')">Nicht indexierte neu indexieren</button>
    <button type="button" class="danger" :disabled="busy" @click="startReindex('all')">Alle neu indexieren</button>
  </div>

  <div aria-live="polite" class="status">
    <p v-if="busy" class="muted">Bitte warten …</p>
    <p v-if="error" class="error">{{ error }}</p>
    <p v-if="info">{{ info }}</p>
  </div>
</template>
