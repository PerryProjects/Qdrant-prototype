<script setup lang="ts">
// A star (favourites) and a menu to put the item on other boards.
import { computed, ref } from 'vue'
import { useToast } from 'primevue/usetoast'
import Popover from 'primevue/popover'
import type { ItemKind } from '../api'
import { errorText } from '../http'
import { boards, favorites, isOn, loadBoards, newBoard, toggle, toggleFavorite } from '../boards'

const props = withDefaults(defineProps<{ kind: ItemKind; id: string; overlay?: boolean }>(), { overlay: false })
const toast = useToast()

loadBoards().catch(() => {}) // the star shows empty until the boards are there; clicking retries

const starred = computed(() => isOn(favorites.value, props.kind, props.id))
const busy = ref(false)

async function star() {
  if (busy.value) return
  busy.value = true
  try {
    const on = await toggleFavorite(props.kind, props.id)
    toast.add({ severity: 'success', summary: on ? 'Zu Favoriten hinzugefügt' : 'Aus Favoriten entfernt', life: 1800 })
  } catch (e) {
    toast.add({ severity: 'error', summary: 'Favoriten', detail: errorText(e), life: 5000 })
  } finally {
    busy.value = false
  }
}

const menu = ref<InstanceType<typeof Popover> | null>(null)
const others = computed(() => boards.list.filter((b) => !b.favorites))
const name = ref('')

async function flip(boardId: string) {
  try {
    await toggle(boardId, props.kind, props.id)
  } catch (e) {
    toast.add({ severity: 'error', summary: 'Board', detail: errorText(e), life: 5000 })
  }
}

async function create() {
  const n = name.value.trim()
  if (!n) return
  try {
    const b = await newBoard(n)
    name.value = ''
    await flip(b.id)
  } catch (e) {
    toast.add({ severity: 'error', summary: 'Board anlegen', detail: errorText(e), life: 5000 })
  }
}

const what = computed(() => (props.kind === 'template' ? 'Vorlage' : 'Bild'))
const base = computed(() =>
  props.overlay
    ? 'grid size-10 place-items-center rounded-full bg-black/45 text-white backdrop-blur transition hover:bg-black/65'
    : 'grid size-11 place-items-center rounded-full text-surface-500 transition hover:bg-surface-100 hover:text-surface-900 dark:hover:bg-surface-800 dark:hover:text-surface-50',
)
</script>

<template>
  <div class="flex items-center gap-1" @click.stop @keydown.stop>
    <button
      type="button"
      :class="[base, { '!text-amber-400': starred && overlay, '!text-amber-500': starred && !overlay }]"
      :aria-pressed="starred"
      :aria-label="starred ? `${what} aus Favoriten entfernen` : `${what} zu Favoriten`"
      :title="starred ? 'Aus Favoriten entfernen' : 'Zu Favoriten'"
      :disabled="busy"
      @click="star"
    >
      <i class="pi" :class="starred ? 'pi-star-fill' : 'pi-star'" aria-hidden="true" />
    </button>
    <button
      type="button"
      :class="base"
      :aria-label="`${what} zu einem Board hinzufügen`"
      title="Zu einem Board hinzufügen"
      aria-haspopup="dialog"
      @click="(e) => menu?.toggle(e)"
    >
      <i class="pi pi-bookmark" aria-hidden="true" />
    </button>
    <Popover ref="menu">
      <div class="w-64" @click.stop @keydown.stop>
        <p class="mb-2 text-sm font-semibold">Zu Board hinzufügen</p>
        <ul class="max-h-64 overflow-y-auto">
          <li v-for="b in others" :key="b.id">
            <label class="flex min-h-10 cursor-pointer items-center gap-3 rounded-lg px-2 hover:bg-surface-100 dark:hover:bg-surface-800">
              <input type="checkbox" class="size-4 accent-[var(--p-primary-color)]" :checked="isOn(b, kind, id)" @change="flip(b.id)" />
              <span class="truncate text-sm">{{ b.name }}</span>
              <i v-if="b.shared" class="pi pi-users muted ml-auto text-xs" aria-label="geteilt" />
            </label>
          </li>
          <li v-if="!others.length" class="muted px-2 py-1 text-sm">Noch keine Boards.</li>
        </ul>
        <form class="mt-2 flex gap-2 border-t border-surface-200 pt-2 dark:border-surface-700" @submit.prevent="create">
          <label :for="`nb-${id}`" class="sr-only">Name des neuen Boards</label>
          <input
            :id="`nb-${id}`"
            v-model="name"
            maxlength="80"
            placeholder="Neues Board …"
            class="h-10 min-w-0 flex-1 rounded-lg border border-surface-200 bg-transparent px-3 text-sm outline-none focus:border-primary dark:border-surface-700"
          />
          <button type="submit" class="grid size-10 place-items-center rounded-lg bg-primary text-primary-contrast disabled:opacity-50" :disabled="!name.trim()" aria-label="Board anlegen">
            <i class="pi pi-plus" aria-hidden="true" />
          </button>
        </form>
      </div>
    </Popover>
  </div>
</template>
