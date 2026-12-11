<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useToast } from 'primevue/usetoast'
import { useConfirm } from 'primevue/useconfirm'
import Button from 'primevue/button'
import Skeleton from 'primevue/skeleton'
import ToggleSwitch from 'primevue/toggleswitch'
import TemplateCard from '../components/TemplateCard.vue'
import TemplateDrawer from '../components/TemplateDrawer.vue'
import ImageGrid from '../components/ImageGrid.vue'
import Lightbox from '../components/Lightbox.vue'
import { deleteBoard, getBoard, streamSuggestions, updateBoard, type Board, type BoardSuggestions, type ItemKind, type Template } from '../api'
import { errorText, isAbort } from '../http'
import { loadBoards, toggle } from '../boards'

const route = useRoute()
const router = useRouter()
const toast = useToast()
const confirm = useConfirm()

const id = computed(() => String(route.params.id))
const board = ref<Board | null>(null)
const error = ref('')
const suggestions = ref<BoardSuggestions | null>(null)
const live = ref<'connecting' | 'live' | 'error'>('connecting')
const liveError = ref('')
const pulse = ref(0) // bumps on every update, for the "aktualisiert" flash

let controller: AbortController | null = null

async function reload(signal?: AbortSignal) {
  try {
    const b = await getBoard(id.value, signal)
    if (!signal?.aborted) board.value = b
  } catch (e) {
    if (!isAbort(e)) error.value = errorText(e)
  }
}

watch(
  id,
  (bid) => {
    controller?.abort()
    const mine = (controller = new AbortController())
    board.value = suggestions.value = null
    error.value = liveError.value = ''
    live.value = 'connecting'
    reload(mine.signal)
    let first = true
    streamSuggestions(
      bid,
      (s) => {
        suggestions.value = s
        live.value = 'live'
        liveError.value = ''
        pulse.value++
        if (!first) reload(mine.signal) // the board changed (here or in another tab): show its new content
        first = false
      },
      mine.signal,
      (msg) => {
        live.value = 'error'
        liveError.value = msg
      },
    )
  },
  { immediate: true },
)
onBeforeUnmount(() => controller?.abort())

const templates = computed(() => board.value?.templates ?? [])
const images = computed(() => board.value?.images ?? [])
const empty = computed(() => board.value && !templates.value.length && !images.value.length)

async function remove(kind: ItemKind, itemId: string) {
  if (!board.value) return
  // Shown at once; the stream brings the new suggestions and the reloaded board.
  if (kind === 'template') board.value.templates = board.value.templates.filter((t) => t.id !== itemId)
  else board.value.images = board.value.images.filter((i) => i.id !== itemId)
  try {
    await loadBoards()
    await toggle(board.value.id, kind, itemId)
  } catch (e) {
    toast.add({ severity: 'error', summary: 'Entfernen', detail: errorText(e), life: 5000 })
    reload()
  }
}

// ---- name, sharing, deleting (owner only) ----

const editing = ref(false)
const name = ref('')
function startRename() {
  name.value = board.value?.name ?? ''
  editing.value = true
}
async function rename() {
  const n = name.value.trim()
  editing.value = false
  if (!board.value || !n || n === board.value.name) return
  try {
    board.value.name = (await updateBoard(board.value.id, { name: n })).name
    loadBoards(true)
  } catch (e) {
    toast.add({ severity: 'error', summary: 'Umbenennen', detail: errorText(e), life: 5000 })
  }
}

const link = computed(() => `${location.origin}/boards/${id.value}`)
const shared = computed({
  get: () => board.value?.shared ?? false,
  set: async (on: boolean) => {
    if (!board.value) return
    try {
      board.value.shared = (await updateBoard(board.value.id, { shared: on })).shared
      loadBoards(true)
      if (on) copyLink()
    } catch (e) {
      toast.add({ severity: 'error', summary: 'Teilen', detail: errorText(e), life: 5000 })
    }
  },
})

async function copyLink() {
  try {
    await navigator.clipboard.writeText(link.value)
    toast.add({ severity: 'success', summary: 'Link kopiert', detail: 'Angemeldete Kollegen können das Board damit ansehen.', life: 3000 })
  } catch {
    toast.add({ severity: 'warn', summary: 'Kopieren nicht möglich', detail: link.value, life: 8000 })
  }
}

function askDelete() {
  if (!board.value) return
  confirm.require({
    header: 'Board löschen?',
    message: `„${board.value.name}“ wird gelöscht. Die Vorlagen und Bilder selbst bleiben erhalten.`,
    acceptProps: { label: 'Löschen', severity: 'danger' },
    rejectProps: { label: 'Abbrechen', severity: 'secondary', text: true },
    accept: async () => {
      try {
        await deleteBoard(board.value!.id)
        await loadBoards(true)
        router.replace({ name: 'boards' })
      } catch (e) {
        toast.add({ severity: 'error', summary: 'Löschen', detail: errorText(e), life: 5000 })
      }
    },
  })
}

// ---- viewing ----

const selected = ref<Template | null>(null)
const openImage = ref<number | null>(null)
const openSuggestion = ref<number | null>(null)
const showSimilar = (imageId: string) => router.push({ name: 'search', query: { similar: imageId } })
</script>

<template>
  <RouterLink :to="{ name: 'boards' }" class="muted mb-4 inline-flex min-h-11 items-center gap-2 text-sm hover:text-primary">
    <i class="pi pi-arrow-left" aria-hidden="true" />Alle Boards
  </RouterLink>

  <p v-if="error" class="card p-6 text-center" role="alert">{{ error }}</p>
  <template v-else-if="!board">
    <Skeleton height="2.5rem" width="16rem" border-radius="0.75rem" />
    <Skeleton height="16rem" border-radius="1rem" class="mt-6" />
  </template>

  <template v-else>
    <header class="mb-6 flex flex-wrap items-center gap-3">
      <span
        class="grid size-12 shrink-0 place-items-center rounded-xl"
        :class="board.favorites ? 'bg-amber-100 text-amber-600 dark:bg-amber-400/15 dark:text-amber-300' : 'bg-primary-50 text-primary dark:bg-primary-400/10'"
      >
        <i class="pi text-lg" :class="board.favorites ? 'pi-star-fill' : 'pi-bookmark'" aria-hidden="true" />
      </span>
      <form v-if="editing" class="flex min-w-0 flex-1 gap-2" @submit.prevent="rename">
        <label for="brename" class="sr-only">Name des Boards</label>
        <input
          id="brename"
          v-model="name"
          maxlength="80"
          autofocus
          class="h-11 min-w-0 flex-1 rounded-xl border border-primary bg-transparent px-3 text-xl font-semibold outline-none ring-4 ring-primary/15"
          @keydown.esc="editing = false"
        />
        <Button type="submit" icon="pi pi-check" aria-label="Namen speichern" />
      </form>
      <div v-else class="min-w-[min(14rem,calc(100%-4rem))] flex-1">
        <h1 class="flex items-center gap-2 text-2xl font-semibold tracking-tight sm:text-3xl">
          <span class="truncate">{{ board.name }}</span>
          <Button
            v-if="board.mine && !board.favorites"
            icon="pi pi-pencil"
            text
            rounded
            size="small"
            aria-label="Board umbenennen"
            @click="startRename"
          />
        </h1>
        <p class="muted text-sm">
          {{ templates.length }} Vorlagen · {{ images.length }} Bilder
          <span v-if="!board.mine"> · von einem Kollegen geteilt</span>
        </p>
      </div>
      <div v-if="board.mine" class="flex flex-wrap items-center gap-2">
        <span class="flex items-center gap-2 text-sm">
          <ToggleSwitch v-model="shared" input-id="bshare" />
          <label for="bshare" class="cursor-pointer select-none">Für Kollegen freigeben</label>
        </span>
        <Button v-if="board.shared" label="Link kopieren" icon="pi pi-link" size="small" severity="secondary" @click="copyLink" />
        <Button v-if="!board.favorites" icon="pi pi-trash" text rounded severity="danger" aria-label="Board löschen" @click="askDelete" />
      </div>
    </header>

    <div v-if="empty" class="card mx-auto max-w-lg p-8 text-center">
      <span class="mx-auto grid size-14 place-items-center rounded-full bg-surface-100 text-surface-500 dark:bg-surface-800">
        <i class="pi text-2xl" :class="board.favorites ? 'pi-star' : 'pi-bookmark'" aria-hidden="true" />
      </span>
      <p class="mt-4 text-lg font-semibold">Noch leer</p>
      <p class="muted mt-1 text-pretty">
        Markiere Vorlagen oder Bilder mit
        <i class="pi pi-star" aria-label="Stern" /> (Favoriten) oder
        <i class="pi pi-bookmark" aria-label="Lesezeichen" /> (Board). Hier erscheinen dann auch passende Vorschläge.
      </p>
      <div class="mt-5 flex justify-center gap-2">
        <RouterLink :to="{ name: 'templates' }"><Button label="Vorlagen" icon="pi pi-envelope" severity="secondary" /></RouterLink>
        <RouterLink :to="{ name: 'search' }"><Button label="Bilder" icon="pi pi-search" severity="secondary" /></RouterLink>
      </div>
    </div>

    <section v-if="templates.length" class="mb-10" aria-labelledby="btpl">
      <h2 id="btpl" class="mb-3 text-lg font-semibold">Vorlagen</h2>
      <ul class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3 2xl:grid-cols-4">
        <li v-for="(t, i) in templates" :key="t.id" class="relative">
          <TemplateCard :t="t" :index="i" :actions="false" @open="selected = t" />
          <Button
            v-if="board.mine"
            icon="pi pi-times"
            rounded
            severity="secondary"
            size="small"
            class="!absolute right-2 top-2"
            :aria-label="`„${t.subject}“ vom Board entfernen`"
            title="Vom Board entfernen"
            @click="remove('template', t.id)"
          />
        </li>
      </ul>
    </section>

    <section v-if="images.length" class="mb-10" aria-labelledby="bimg">
      <h2 id="bimg" class="mb-3 text-lg font-semibold">Bilder</h2>
      <ImageGrid :items="images" @open="openImage = $event" />
      <ul v-if="board.mine" class="mt-2 flex flex-wrap gap-2" aria-label="Bilder entfernen">
        <li v-for="img in images" :key="img.id">
          <Button
            :label="img.filename"
            icon="pi pi-times"
            size="small"
            text
            severity="secondary"
            :aria-label="`${img.filename} vom Board entfernen`"
            @click="remove('image', img.id)"
          />
        </li>
      </ul>
    </section>

    <section v-if="!empty" aria-labelledby="bsug" class="border-t border-surface-200 pt-8 dark:border-surface-800">
      <div class="mb-4 flex flex-wrap items-center gap-3">
        <h2 id="bsug" class="text-lg font-semibold">Vorschläge</h2>
        <span
          class="inline-flex items-center gap-2 rounded-full px-2.5 py-0.5 text-xs font-medium"
          :class="{
            'bg-emerald-50 text-emerald-700 dark:bg-emerald-400/10 dark:text-emerald-300': live === 'live',
            'bg-surface-100 text-surface-600 dark:bg-surface-800 dark:text-surface-300': live === 'connecting',
            'bg-red-50 text-red-700 dark:bg-red-400/10 dark:text-red-300': live === 'error',
          }"
          role="status"
        >
          <span class="relative flex size-2">
            <span v-if="live === 'live'" :key="pulse" class="absolute inline-flex size-full animate-ping rounded-full bg-emerald-400 opacity-75 [animation-iteration-count:2]" />
            <span class="relative inline-flex size-2 rounded-full" :class="live === 'live' ? 'bg-emerald-500' : live === 'error' ? 'bg-red-500' : 'bg-surface-400'" />
          </span>
          {{ live === 'live' ? 'Live' : live === 'error' ? 'Unterbrochen' : 'Verbinde …' }}
        </span>
        <p class="muted w-full text-sm">
          Ähnlich zu dem, was auf dem Board liegt. Jede Änderung am Board aktualisiert die Vorschläge sofort.
          <span v-if="!board.mine">Bild-Vorschläge kommen aus deiner eigenen Bibliothek.</span>
        </p>
        <p v-if="liveError" class="w-full text-sm text-red-600 dark:text-red-300" role="alert">{{ liveError }}</p>
      </div>

      <template v-if="!suggestions">
        <ul class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3 2xl:grid-cols-4" aria-hidden="true">
          <li v-for="i in 4" :key="i"><Skeleton height="20rem" border-radius="1rem" /></li>
        </ul>
      </template>
      <template v-else>
        <h3 v-if="suggestions.templates.length" class="muted mb-3 text-sm font-medium uppercase tracking-wide">Vorlagen</h3>
        <ul v-if="suggestions.templates.length" class="mb-8 grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3 2xl:grid-cols-4">
          <li v-for="(t, i) in suggestions.templates" :key="t.id">
            <TemplateCard :t="t" :index="i" compact @open="selected = t" />
          </li>
        </ul>
        <h3 v-if="suggestions.images.length" class="muted mb-3 text-sm font-medium uppercase tracking-wide">Bilder aus deiner Bibliothek</h3>
        <ImageGrid v-if="suggestions.images.length" :items="suggestions.images" boardable @open="openSuggestion = $event" />
        <p v-if="!suggestions.templates.length && !suggestions.images.length" class="muted text-sm">
          Keine Vorschläge – es gibt nichts, das ähnlich genug ist.
        </p>
      </template>
    </section>
  </template>

  <TemplateDrawer v-model="selected" />
  <Lightbox
    v-model:index="openImage"
    :items="images"
    context="library"
    :boardable="board?.mine ?? false"
    @similar="(it) => board?.mine && showSimilar(it.id)"
  />
  <Lightbox v-model:index="openSuggestion" :items="suggestions?.images ?? []" context="similar" @similar="(it) => showSimilar(it.id)" />
</template>
