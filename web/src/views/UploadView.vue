<script setup lang="ts">
import { onBeforeUnmount, reactive, ref } from 'vue'
import { ApiError, errorText } from '../http'
import { getImage, uploadImage } from '../api'
import { formatBytes } from '../format'
import StatusBadge, { type BadgeKind } from '../components/StatusBadge.vue'

type State = 'waiting' | 'uploading' | 'pending' | 'saved' | 'indexed' | 'failed' | 'invalid' | 'timeout'

interface Row {
  key: number
  file: File
  state: State
  message: string
}

const ALLOWED = ['image/jpeg', 'image/png', 'image/webp', 'image/gif']
const MAX_BYTES = 25 * 1024 * 1024
const PARALLEL = 3
const POLL_MS = 1500
const POLL_GIVE_UP_MS = 3 * 60 * 1000

const labels: Record<State, [BadgeKind, string]> = {
  waiting: ['busy', 'wartet auf Upload'],
  uploading: ['busy', 'wird hochgeladen'],
  pending: ['pending', 'wartet auf Indexierung'],
  saved: ['pending', 'gespeichert, nicht eingeplant'],
  indexed: ['indexed', 'indexiert'],
  failed: ['failed', 'fehlgeschlagen'],
  invalid: ['failed', 'abgelehnt'],
  timeout: ['pending', 'Zeitüberschreitung'],
}

const rows = ref<Row[]>([])
const dragging = ref(false)
const queue: Row[] = []
let running = 0
let alive = true
let nextKey = 0

onBeforeUnmount(() => {
  alive = false
  queue.length = 0
})

function validate(file: File): string {
  if (!ALLOWED.includes(file.type)) {
    return `Dateityp „${file.type || 'unbekannt'}“ wird nicht unterstützt. Erlaubt sind JPEG, PNG, WebP und GIF.`
  }
  if (file.size > MAX_BYTES) return `Die Datei ist mit ${formatBytes(file.size)} größer als das Limit von 25 MB.`
  if (file.size === 0) return 'Die Datei ist leer.'
  return ''
}

function add(files: FileList | File[]) {
  for (const file of files) {
    const problem = validate(file)
    const row = reactive<Row>({
      key: nextKey++,
      file,
      state: problem ? 'invalid' : 'waiting',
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
  try {
    const res = await uploadImage(row.file)
    if (!res.queued) {
      // Stored, but the job queue could not be reached: nothing will index the image until an administrator
      // re-indexes, so waiting and polling would only end in a time-out.
      row.state = 'saved'
      row.message =
        'Das Bild ist gespeichert, die Indexierung konnte aber noch nicht eingeplant werden. Ein Administrator kann sie nachholen.'
      return
    }
    row.state = 'pending'
    // Polling runs independently of the upload slots.
    void poll(row, res.id)
  } catch (e) {
    row.state = 'failed'
    row.message = errorText(e)
  }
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
        row.message = img.error || 'unbekannter Fehler'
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
</script>

<template>
  <h1>Bilder hochladen</h1>
  <div
    class="dropzone"
    :class="{ dragging }"
    @dragenter.prevent="dragging = true"
    @dragover.prevent="dragging = true"
    @dragleave.prevent="dragging = false"
    @drop.prevent="onDrop"
  >
    <p>Bilder hierher ziehen oder auswählen</p>
    <label for="files" class="sr-only">Bilddateien auswählen</label>
    <input id="files" type="file" multiple accept="image/jpeg,image/png,image/webp,image/gif" @change="onPick" />
    <p class="muted caption">JPEG, PNG, WebP oder GIF, höchstens 25 MB pro Datei.</p>
  </div>

  <ul class="rows" aria-live="polite">
    <li v-for="row in rows" :key="row.key" class="card file-row">
      <div class="file-main">
        <span class="name">{{ row.file.name }}</span>
        <span class="muted">{{ formatBytes(row.file.size) }}</span>
      </div>
      <StatusBadge :kind="labels[row.state][0]" :label="labels[row.state][1]" />
      <p v-if="row.message" class="file-msg" :class="row.state === 'timeout' || row.state === 'saved' ? 'muted' : 'error'">
        {{ row.message }}
      </p>
    </li>
  </ul>
</template>
