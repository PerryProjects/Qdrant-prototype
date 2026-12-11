<script setup lang="ts">
import { computed, ref } from 'vue'
import { m } from 'motion-v'
import { useToast } from 'primevue/usetoast'
import Button from 'primevue/button'
import Skeleton from 'primevue/skeleton'
import { boards, loadBoards, newBoard } from '../boards'
import { errorText } from '../http'

const toast = useToast()
const error = ref('')
const name = ref('')
const creating = ref(false)

loadBoards(true).catch((e) => (error.value = errorText(e)))

const count = (b: (typeof boards.list)[number], kind: 'template' | 'image') => b.items.filter((i) => i.kind === kind).length
const sorted = computed(() => [...boards.list].sort((a, b) => Number(b.favorites) - Number(a.favorites) || b.updated_at.localeCompare(a.updated_at)))

async function create() {
  const n = name.value.trim()
  if (!n) return
  creating.value = true
  try {
    await newBoard(n)
    name.value = ''
  } catch (e) {
    toast.add({ severity: 'error', summary: 'Board anlegen', detail: errorText(e), life: 5000 })
  } finally {
    creating.value = false
  }
}
</script>

<template>
  <div class="mb-6 flex flex-wrap items-end justify-between gap-4">
    <div>
      <h1 class="text-2xl font-semibold tracking-tight sm:text-3xl">Boards</h1>
      <p class="muted mt-1 max-w-xl text-pretty">
        Sammle Vorlagen und Bilder, z. B. für eine Kampagne. Zu jedem Board gibt es passende Vorschläge, die sich live
        aktualisieren, sobald du etwas hinzufügst.
      </p>
    </div>
    <form class="flex w-full gap-2 sm:w-auto" @submit.prevent="create">
      <label for="bname" class="sr-only">Name des neuen Boards</label>
      <input
        id="bname"
        v-model="name"
        maxlength="80"
        placeholder="Neues Board, z. B. Sommer-Sale"
        class="h-11 min-w-0 flex-1 rounded-xl border border-surface-200 bg-white px-4 outline-none focus:border-primary focus:ring-4 focus:ring-primary/15 sm:w-72 dark:border-surface-700 dark:bg-surface-900"
      />
      <Button type="submit" label="Anlegen" icon="pi pi-plus" :loading="creating" :disabled="!name.trim()" />
    </form>
  </div>

  <p v-if="error" class="card p-6 text-center" role="alert">{{ error }}</p>
  <ul v-else class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3">
    <template v-if="!boards.loaded">
      <li v-for="i in 3" :key="i" aria-hidden="true"><Skeleton height="8rem" border-radius="1rem" /></li>
    </template>
    <li v-for="(b, i) in sorted" v-else :key="b.id">
      <m.div :initial="{ opacity: 0, y: 12 }" :animate="{ opacity: 1, y: 0 }" :transition="{ delay: Math.min(i, 10) * 0.03 }">
        <RouterLink
          :to="{ name: 'boards-detail', params: { id: b.id } }"
          class="card flex h-full flex-col gap-3 p-5 transition-shadow hover:shadow-lg"
        >
          <span class="flex items-center gap-3">
            <span
              class="grid size-11 shrink-0 place-items-center rounded-xl"
              :class="b.favorites ? 'bg-amber-100 text-amber-600 dark:bg-amber-400/15 dark:text-amber-300' : 'bg-primary-50 text-primary dark:bg-primary-400/10'"
            >
              <i class="pi" :class="b.favorites ? 'pi-star-fill' : 'pi-bookmark'" aria-hidden="true" />
            </span>
            <span class="min-w-0">
              <span class="block truncate font-semibold">{{ b.name }}</span>
              <span class="muted text-sm">
                {{ count(b, 'template') }} Vorlagen · {{ count(b, 'image') }} Bilder
              </span>
            </span>
            <i v-if="b.shared" class="pi pi-users muted ml-auto" title="Geteilt" aria-label="geteilt" />
          </span>
        </RouterLink>
      </m.div>
    </li>
  </ul>
</template>
