<script setup lang="ts">
const links = [
  { name: 'templates', label: 'Suche', icon: 'pi pi-search' },
  { name: 'templates-groups', label: 'Gruppen', icon: 'pi pi-th-large' },
  { name: 'templates-duplicates', label: 'Duplikate', icon: 'pi pi-clone' },
]
</script>

<template>
  <nav aria-label="Vorlagen" class="mb-6 flex justify-center">
    <div class="inline-flex rounded-full bg-surface-200/60 p-1 dark:bg-surface-800">
      <RouterLink
        v-for="l in links"
        :key="l.name"
        :to="{ name: l.name }"
        class="flex min-h-10 items-center gap-2 rounded-full px-4 text-sm font-medium text-surface-600 transition hover:text-surface-900 dark:text-surface-300 dark:hover:text-surface-50"
        exact-active-class="!bg-white !text-surface-900 shadow-sm dark:!bg-surface-900 dark:!text-surface-50"
        :class="{ '!bg-white !text-surface-900 shadow-sm dark:!bg-surface-900 dark:!text-surface-50': $route.name === l.name }"
      >
        <i :class="l.icon" aria-hidden="true" />{{ l.label }}
      </RouterLink>
    </div>
  </nav>
</template>
