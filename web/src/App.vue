<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter, type LocationQuery } from 'vue-router'
import { AnimatePresence, LazyMotion, MotionConfig, domAnimation, m } from 'motion-v'
import Toast from 'primevue/toast'
import ConfirmDialog from 'primevue/confirmdialog'
import { logout, session } from './session'
import { cycleTheme, themeIcon, themeLabel, themeMode } from './theme'

const route = useRoute()
const router = useRouter()

// The search tabs return to their last search instead of an empty page.
const lastSearch = ref<LocationQuery>({})
const lastTemplates = ref<LocationQuery>({})
watch(
  () => route.query,
  (q) => {
    if (route.name === 'search') lastSearch.value = q
    if (route.name === 'templates') lastTemplates.value = q
  },
)

// A tab is also active on its sub-pages (templates-groups belongs to templates).
const isActive = (name: string) => route.name === name || String(route.name).startsWith(`${name}-`)

const tabs = computed(() =>
  [
    { name: 'search', label: 'Suche', icon: 'pi pi-search', to: { name: 'search', query: lastSearch.value } },
    { name: 'templates', label: 'Vorlagen', icon: 'pi pi-envelope', to: { name: 'templates', query: lastTemplates.value } },
    { name: 'boards', label: 'Boards', icon: 'pi pi-bookmark', to: { name: 'boards' } },
    { name: 'upload', label: 'Hochladen', icon: 'pi pi-cloud-upload', to: { name: 'upload' } },
    { name: 'library', label: 'Bibliothek', icon: 'pi pi-images', to: { name: 'library' } },
    { name: 'admin', label: 'Admin', icon: 'pi pi-chart-bar', to: { name: 'admin' }, admin: true },
  ].filter((t) => !t.admin || session.user?.role === 'admin'),
)

async function signOut() {
  await logout()
  router.replace({ name: 'login' })
}

const themeTitle = computed(() => `Darstellung: ${themeLabel[themeMode.value]} (umschalten)`)
</script>

<template>
  <LazyMotion :features="domAnimation">
  <MotionConfig reduced-motion="user">
    <a
      href="#main"
      class="sr-only focus:not-sr-only focus:fixed focus:left-3 focus:top-3 focus:z-[100] focus:rounded-lg focus:bg-primary focus:px-4 focus:py-2 focus:text-primary-contrast"
    >
      Zum Inhalt springen
    </a>
    <Toast position="top-center" class="toast-safe" />
    <ConfirmDialog :draggable="false" class="w-[min(28rem,calc(100vw-2rem))]" />

    <header
      v-if="session.user"
      class="sticky top-0 z-40 border-b border-surface-200/70 bg-surface-50/80 pt-[env(safe-area-inset-top)] backdrop-blur-xl dark:border-surface-800/80 dark:bg-surface-950/75"
    >
      <div class="mx-auto flex h-14 max-w-[1600px] items-center gap-2 px-4 md:h-16 md:px-8">
        <RouterLink
          :to="{ name: 'search' }"
          class="flex items-center gap-2.5 rounded-lg font-semibold tracking-tight"
          aria-label="Bildsuche, zur Startseite"
        >
          <span class="grid size-8 place-items-center rounded-[10px] bg-primary text-primary-contrast shadow-sm">
            <i class="pi pi-search text-sm" aria-hidden="true" />
          </span>
          <span class="text-[1.05rem]">Bildsuche</span>
        </RouterLink>

        <nav aria-label="Hauptnavigation" class="ml-6 hidden items-center gap-1 md:flex">
          <RouterLink
            v-for="t in tabs"
            :key="t.name"
            :to="t.to"
            class="relative flex h-10 items-center gap-2 rounded-full px-4 text-sm font-medium text-surface-600 transition-colors hover:text-surface-900 dark:text-surface-400 dark:hover:text-surface-50"
            :class="{ '!text-surface-900 dark:!text-surface-50': isActive(t.name) }"
            :aria-current="isActive(t.name) ? 'page' : undefined"
          >
            <span v-if="isActive(t.name)" class="absolute inset-0 -z-10 rounded-full bg-surface-200/70 dark:bg-surface-800" aria-hidden="true" />
            <i :class="t.icon" class="text-[0.95rem]" aria-hidden="true" />
            {{ t.label }}
          </RouterLink>
        </nav>

        <div class="ml-auto flex items-center gap-1">
          <span class="muted mr-2 hidden max-w-56 truncate text-sm lg:inline" :title="session.user.email">
            {{ session.user.email }}
          </span>
          <button
            type="button"
            class="grid size-11 place-items-center rounded-full text-surface-600 transition hover:bg-surface-200/70 active:scale-95 dark:text-surface-300 dark:hover:bg-surface-800"
            :aria-label="themeTitle"
            :title="themeTitle"
            @click="cycleTheme"
          >
            <i :class="themeIcon[themeMode]" aria-hidden="true" />
          </button>
          <button
            type="button"
            class="grid size-11 place-items-center rounded-full text-surface-600 transition hover:bg-surface-200/70 active:scale-95 dark:text-surface-300 dark:hover:bg-surface-800"
            aria-label="Abmelden"
            title="Abmelden"
            @click="signOut"
          >
            <i class="pi pi-sign-out" aria-hidden="true" />
          </button>
        </div>
      </div>
    </header>

    <main
      id="main"
      class="mx-auto w-full max-w-[1600px] px-4 md:px-8"
      :class="session.user ? 'pb-[calc(6rem+env(safe-area-inset-bottom))] pt-5 md:pb-16 md:pt-8' : ''"
    >
      <RouterView v-slot="{ Component, route: r }">
        <AnimatePresence mode="wait">
          <m.div
            :key="String(r.name)"
            :initial="{ opacity: 0, y: 8 }"
            :animate="{ opacity: 1, y: 0 }"
            :exit="{ opacity: 0, y: -4 }"
            :transition="{ duration: 0.22, ease: [0.22, 1, 0.36, 1] }"
          >
            <component :is="Component" />
          </m.div>
        </AnimatePresence>
      </RouterView>
    </main>

    <nav
      v-if="session.user"
      aria-label="Hauptnavigation"
      class="fixed inset-x-0 bottom-0 z-40 border-t border-surface-200/70 bg-white/85 pb-[env(safe-area-inset-bottom)] backdrop-blur-xl md:hidden dark:border-surface-800 dark:bg-surface-900/85"
    >
      <ul class="mx-auto flex max-w-md">
        <li v-for="t in tabs" :key="t.name" class="flex-1">
          <RouterLink
            :to="t.to"
            class="relative flex min-h-16 flex-col items-center justify-center gap-1 text-[0.7rem] font-medium text-surface-500 transition-colors dark:text-surface-400"
            :class="{ '!text-primary': isActive(t.name) }"
            :aria-current="isActive(t.name) ? 'page' : undefined"
          >
            <span v-if="isActive(t.name)" class="absolute top-2 -z-10 h-8 w-14 rounded-full bg-primary-100 dark:bg-primary-400/15" aria-hidden="true" />
            <i :class="t.icon" class="mt-1 text-lg" aria-hidden="true" />
            {{ t.label }}
          </RouterLink>
        </li>
      </ul>
    </nav>
  </MotionConfig>
  </LazyMotion>
</template>
