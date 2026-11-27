<script setup lang="ts">
import { useRouter } from 'vue-router'
import { logout, session } from './session'

const router = useRouter()

async function signOut() {
  await logout()
  router.replace({ name: 'login' })
}
</script>

<template>
  <header v-if="session.user" class="topbar">
    <div class="wrap topbar-inner">
      <strong class="brand">Bildsuche</strong>
      <nav aria-label="Hauptnavigation" class="nav">
        <RouterLink :to="{ name: 'search' }">Suche</RouterLink>
        <RouterLink :to="{ name: 'upload' }">Hochladen</RouterLink>
        <RouterLink :to="{ name: 'library' }">Bibliothek</RouterLink>
        <RouterLink v-if="session.user.role === 'admin'" :to="{ name: 'admin' }">Admin</RouterLink>
      </nav>
      <div class="userbox">
        <span class="muted email">{{ session.user.email }}</span>
        <button type="button" class="secondary" @click="signOut">Abmelden</button>
      </div>
    </div>
  </header>
  <main class="wrap">
    <RouterView />
  </main>
</template>
