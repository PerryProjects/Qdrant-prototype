<script setup lang="ts">
import { ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { search, type SearchResponse } from '../api'
import { errorText } from '../http'

const route = useRoute()
const router = useRouter()
const input = ref('')
const loading = ref(false)
const error = ref('')
const data = ref<SearchResponse | null>(null)
let seq = 0

async function run(q: string) {
  const mine = ++seq
  loading.value = true
  error.value = ''
  try {
    const res = await search(q)
    if (mine === seq) data.value = res
  } catch (e) {
    if (mine === seq) {
      data.value = null
      error.value = errorText(e)
    }
  } finally {
    if (mine === seq) loading.value = false
  }
}

function submit() {
  const q = input.value.trim()
  if (!q) return
  if (q === route.query.q) run(q) // same URL: no navigation, so search again explicitly
  else router.push({ query: { q } })
}

// The URL is the source of truth: ?q= on load and on back/forward runs the search.
watch(
  () => route.query.q,
  (v) => {
    const q = typeof v === 'string' ? v.trim() : ''
    input.value = typeof v === 'string' ? v : ''
    if (q) run(q)
    else {
      seq++
      data.value = null
      error.value = ''
      loading.value = false
    }
  },
  { immediate: true },
)
</script>

<template>
  <h1>Bildsuche</h1>
  <form class="row" role="search" @submit.prevent="submit">
    <label for="q" class="sr-only">Suchtext</label>
    <input
      id="q"
      v-model="input"
      type="search"
      maxlength="500"
      placeholder="z. B. „ein Hund am Strand“ oder “red car”"
      autocomplete="off"
      required
    />
    <button type="submit" :disabled="loading">Suchen</button>
  </form>

  <div aria-live="polite" class="status">
    <p v-if="loading" class="muted">Suche läuft …</p>
    <p v-else-if="error" class="error">{{ error }}</p>
    <p v-else-if="data && !data.results.length">Keine Treffer</p>
    <p v-else-if="data" class="muted caption">
      {{ data.results.length }} Treffer · Modell: {{ data.model }}
    </p>
  </div>

  <ul v-if="data?.results.length" class="grid">
    <li v-for="r in data.results" :key="r.id" class="card tile">
      <a :href="r.url" target="_blank" rel="noopener">
        <img :src="r.url" :alt="r.filename" loading="lazy" />
      </a>
      <div class="tile-body">
        <span class="name">{{ r.filename }}</span>
        <span class="muted">Score {{ r.score.toFixed(3) }}</span>
      </div>
    </li>
  </ul>
</template>
