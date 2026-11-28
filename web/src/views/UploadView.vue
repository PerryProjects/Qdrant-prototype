<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import { useEventListener } from '@vueuse/core'
import { AnimatePresence, m } from 'motion-v'
import Button from 'primevue/button'
import { ApiError, MAX_UPLOAD_MIB, errorText } from '../http'
import { getImage, uploadImage } from '../api'
import { formatBytes } from '../format'
import StatusBadge, { type BadgeKind } from '../components/StatusBadge.vue'

type State = 'waiting' | 'uploading' | 'pending' | 'saved' | 'indexed' | 'failed' | 'invalid' | 'timeout'

interface Row {
  key: number
  file: File
  preview: string
  state: State
  progress: number
  message: string
}

const ALLOWED = ['image/jpeg', 'image/png', 'image/webp', 'image/gif']
const MAX_BYTES = MAX_UPLOAD_MIB * 1024 * 1024
const PARALLEL = 3
const POLL_MS = 1500
const POLL_GIVE_UP_MS = 3 * 60 * 1000

const labels: Record<State, [BadgeKind, string]> = {
  waiting: ['busy', 'In der Warteschlange'],
  uploading: ['busy', 'Wird hochgeladen'],
  pending: ['pending', 'Wird indexiert'],
  saved: ['pending', 'Gespeichert, nicht eingeplant'],
  indexed: ['indexed', 'Indexiert'],
  failed: ['failed', 'Fehlgeschlagen'],
  invalid: ['failed', 'Abgelehnt'],
  timeout: ['pending', 'Dauert länger'],
}

const router = useRouter()
const rows = ref<Row[]>([])
const dragging = ref(false)
const picker = ref<HTMLInputElement | null>(null)
const queue: Row[] = []
let running = 0
let alive = true
let nextKey = 0

onBeforeUnmount(() => {
  alive = false
  queue.length = 0
  for (const r of rows.value) URL.revokeObjectURL(r.preview)
})

function validate(file: File): string {
  if (!ALLOWED.includes(file.type)) {
    return `Dateityp „${file.type || 'unbekannt'}“ wird nicht unterstützt. Erlaubt sind JPEG, PNG, WebP und GIF.`
  }
  if (file.size > MAX_BYTES) return `Die Datei ist ${formatBytes(file.size)} groß, erlaubt sind höchstens ${MAX_UPLOAD_MIB} MiB.`
  if (file.size === 0) return 'Die Datei ist leer.'
  return ''
}

function add(files: FileList | File[]) {
  for (const file of files) {
    const problem = validate(file)
    const row = reactive<Row>({
      key: nextKey++,
      file,
      preview: ALLOWED.includes(file.type) ? URL.createObjectURL(file) : '',
      state: problem ? 'invalid' : 'waiting',
      progress: 0,
      message: problem,
    })
    rows.value.unshift(row)
    if (!problem) queue.push(row)
  }
  pump()
}

function onPick(e: Event) {
  const input = e.target as HTMLInputElement
  if (input.files) add(input.files)
  input.value = '' // allow picking the same file again
}

function onDrop(e: DragEvent) {
  dragging.value = false
  if (e.dataTransfer?.files.length) add(e.dataTransfer.files)
}

// Paste images from the clipboard anywhere on the page.
useEventListener(window, 'paste', (e: ClipboardEvent) => {
  const files = [...(e.clipboardData?.files ?? [])]
  if (!files.length) return
  e.preventDefault()
  add(files.map((f, i) => (f.name && f.name !== 'image.png' ? f : new File([f], `Eingefügt-${Date.now()}-${i + 1}.${f.type.split('/')[1] ?? 'png'}`, { type: f.type }))))
})

function pump() {
  while (alive && running < PARALLEL && queue.length) {
    const row = queue.shift()!
    running++
    upload(row).finally(() => {
      running--
      pump()
    })
  }
}

async function upload(row: Row) {
  row.state = 'uploading'
  row.progress = 0
  row.message = ''
  try {
    const res = await uploadImage(row.file, (p) => (row.progress = p))
    row.progress = 1
    if (!res.queued) {
      // Stored, but the job queue could not be reached: nothing will index the image until an administrator
      // re-indexes, so waiting and polling would only end in a time-out.
      row.state = 'saved'
      row.message = 'Das Bild ist gespeichert, die Indexierung konnte aber noch nicht eingeplant werden. Ein Administrator kann sie nachholen.'
      return
    }
    row.state = 'pending'
    void poll(row, res.id) // polling runs independently of the upload slots
  } catch (e) {
    row.state = 'failed'
    row.message = errorText(e)
  }
}

function retry(row: Row) {
  row.state = 'waiting'
  queue.push(row)
  pump()
}

function remove(row: Row) {
  URL.revokeObjectURL(row.preview)
  rows.value = rows.value.filter((r) => r !== row)
  const i = queue.indexOf(row)
  if (i >= 0) queue.splice(i, 1)
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms))

async function poll(row: Row, id: string) {
  const deadline = Date.now() + POLL_GIVE_UP_MS
  let errors = 0
  while (alive && Date.now() < deadline) {
    await sleep(POLL_MS)
    if (!alive) return
    try {
      const img = await getImage(id)
      errors = 0
      if (img.status === 'indexed') {
        row.state = 'indexed'
        return
      }
      if (img.status === 'failed') {
        row.state = 'failed'
        row.message = img.error || 'Unbekannter Fehler bei der Indexierung.'
        return
      }
    } catch (e) {
      // Tolerate short outages; give up on client errors or repeated failures.
      const fatal = e instanceof ApiError && e.status >= 400 && e.status < 500 && e.status !== 429
      if (fatal || ++errors >= 3) {
        row.state = 'failed'
        row.message = `Status konnte nicht abgefragt werden: ${errorText(e)}`
        return
      }
    }
  }
  if (alive) {
    row.state = 'timeout'
    row.message = 'Die Indexierung dauert ungewöhnlich lange. Den aktuellen Stand siehst du in der Bibliothek.'
  }
}

const done = computed(() => rows.value.filter((r) => r.state === 'indexed').length)
const finished = computed(() => rows.value.some((r) => ['indexed', 'invalid', 'saved', 'timeout'].includes(r.state)))
const clearFinished = () =>
  rows.value.filter((r) => ['indexed', 'invalid', 'saved', 'timeout'].includes(r.state)).forEach(remove)
// Upload retries make sense for transfer errors only; a server-side indexing failure would just repeat.
const canRetry = (r: Row) => r.state === 'failed' && r.progress < 1
const busy = (r: Row) => r.state === 'waiting' || r.state === 'uploading' || r.state === 'pending'
</script>

<template>
  <h1 class="page-title">Hochladen</h1>
  <p class="muted mt-1 text-sm">Neue Bilder werden automatisch indexiert und sind danach über die Suche auffindbar.</p>

  <div
    class="relative mt-5 flex flex-col items-center justify-center rounded-3xl border-2 border-dashed px-6 py-10 text-center transition-colors sm:py-16"
    :class="
      dragging
        ? 'border-primary bg-primary-50 dark:bg-primary-400/10'
        : 'border-surface-300 bg-white/60 dark:border-surface-700 dark:bg-surface-900/50'
    "
    @dragenter.prevent="dragging = true"
    @dragover.prevent="dragging = true"
    @dragleave.self.prevent="dragging = false"
    @drop.prevent="onDrop"
  >
    <m.span
      class="grid size-16 place-items-center rounded-2xl bg-primary-50 text-primary dark:bg-primary-400/15"
      :animate="dragging ? { scale: 1.12, rotate: -4 } : { scale: 1, rotate: 0 }"
      :transition="{ type: 'spring', stiffness: 300, damping: 18 }"
    >
      <i class="pi pi-cloud-upload text-3xl" aria-hidden="true" />
    </m.span>
    <p class="mt-4 text-lg font-semibold">
      <span class="hidden sm:inline">Bilder hierher ziehen</span>
      <span class="sm:hidden">Bilder hinzufügen</span>
    </p>
    <p class="muted mt-1 hidden text-sm sm:block">oder aus der Zwischenablage einfügen (Strg/⌘ + V)</p>
    <Button
      class="mt-5 !min-h-11"
      rounded
      icon="pi pi-images"
      label="Dateien auswählen"
      @click="picker?.click()"
    />
    <input
      ref="picker"
      type="file"
      class="sr-only"
      accept="image/*"
      multiple
      aria-label="Bilddateien auswählen"
      tabindex="-1"
      @change="onPick"
    />
    <p class="muted mt-4 text-xs">JPEG, PNG, WebP oder GIF · höchstens {{ MAX_UPLOAD_MIB }} MiB pro Bild</p>
  </div>

  <section v-if="rows.length" class="mt-8" aria-labelledby="uploads-title">
    <div class="mb-3 flex flex-wrap items-center gap-x-3 gap-y-1">
      <h2 id="uploads-title" class="font-semibold">Uploads</h2>
      <span class="muted text-sm" aria-live="polite">{{ done }} von {{ rows.length }} indexiert</span>
      <div class="ml-auto flex whitespace-nowrap">
        <Button v-if="finished" label="Erledigte ausblenden" text size="small" @click="clearFinished" />
        <Button
          v-if="done"
          label="Zur Bibliothek"
          icon="pi pi-arrow-right"
          icon-pos="right"
          text
          size="small"
          @click="router.push({ name: 'library' })"
        />
      </div>
    </div>
    <ul class="flex flex-col gap-2">
      <AnimatePresence :initial="false">
        <m.li
          v-for="row in rows"
          :key="row.key"
          class="card flex items-start gap-3 p-3"
          :initial="{ opacity: 0, y: -8 }"
          :animate="{ opacity: 1, y: 0 }"
          :exit="{ opacity: 0, x: 24 }"
          :transition="{ duration: 0.25 }"
        >
          <div class="relative size-16 shrink-0 overflow-hidden rounded-xl bg-surface-100 dark:bg-surface-800">
            <img v-if="row.preview" :src="row.preview" alt="" class="size-full object-cover" />
            <i v-else class="pi pi-file absolute inset-0 m-auto size-fit text-xl text-surface-400" aria-hidden="true" />
            <AnimatePresence>
              <m.span
                v-if="row.state === 'indexed'"
                class="absolute inset-0 grid place-items-center bg-emerald-600/70 text-white"
                :initial="{ opacity: 0, scale: 0.6 }"
                :animate="{ opacity: 1, scale: 1 }"
                :transition="{ type: 'spring', stiffness: 400, damping: 20 }"
              >
                <i class="pi pi-check text-xl" aria-hidden="true" />
              </m.span>
            </AnimatePresence>
          </div>

          <div class="min-w-0 flex-1">
            <div class="flex items-start gap-2">
              <p class="min-w-0 flex-1 truncate text-sm font-medium" :title="row.file.name">{{ row.file.name }}</p>
              <AnimatePresence mode="wait" :initial="false">
                <m.span
                  :key="row.state"
                  :initial="{ opacity: 0, y: 6 }"
                  :animate="{ opacity: 1, y: 0 }"
                  :exit="{ opacity: 0, y: -6 }"
                  :transition="{ duration: 0.18 }"
                >
                  <StatusBadge :kind="labels[row.state][0]" :label="labels[row.state][1]" />
                </m.span>
              </AnimatePresence>
            </div>
            <p class="muted mt-0.5 text-xs tabular-nums">
              {{ formatBytes(row.file.size) }}
              <template v-if="row.state === 'uploading'"> · {{ Math.round(row.progress * 100) }} %</template>
            </p>
            <div
              v-if="row.state === 'uploading' || row.state === 'waiting'"
              class="mt-2 h-1.5 overflow-hidden rounded-full bg-surface-100 dark:bg-surface-800"
              role="progressbar"
              :aria-label="`Upload ${row.file.name}`"
              aria-valuemin="0"
              aria-valuemax="100"
              :aria-valuenow="Math.round(row.progress * 100)"
            >
              <div class="h-full rounded-full bg-primary transition-[width] duration-200" :style="{ width: `${row.progress * 100}%` }" />
            </div>
            <div v-else-if="row.state === 'pending'" class="mt-2 h-1.5 overflow-hidden rounded-full bg-amber-100 dark:bg-amber-400/10">
              <div class="indeterminate h-full w-1/3 rounded-full bg-amber-500" />
            </div>
            <p
              v-if="row.message"
              class="mt-1.5 text-xs"
              :class="row.state === 'timeout' || row.state === 'saved' ? 'muted' : 'text-red-600 dark:text-red-400'"
            >
              {{ row.message }}
            </p>
          </div>

          <div class="flex shrink-0 flex-col gap-1">
            <Button
              v-if="canRetry(row)"
              icon="pi pi-refresh"
              text
              rounded
              aria-label="Erneut versuchen"
              title="Erneut versuchen"
              class="!size-11"
              @click="retry(row)"
            />
            <Button
              v-if="!busy(row) || row.state === 'waiting'"
              icon="pi pi-times"
              text
              rounded
              severity="secondary"
              :aria-label="`${row.file.name} aus der Liste entfernen`"
              title="Entfernen"
              class="!size-11"
              @click="remove(row)"
            />
          </div>
        </m.li>
      </AnimatePresence>
    </ul>
  </section>
</template>

<style scoped>
.indeterminate {
  animation: slide 1.2s ease-in-out infinite;
}
@keyframes slide {
  from {
    transform: translateX(-100%);
  }
  to {
    transform: translateX(300%);
  }
}
</style>
