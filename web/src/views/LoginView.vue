<script setup lang="ts">
import { ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { login } from '../session'
import { errorText } from '../http'

const route = useRoute()
const router = useRouter()
const email = ref('')
const password = ref('')
const busy = ref(false)
const error = ref('')

// Only accept same-site paths as redirect target.
function target(): string {
  const r = route.query.redirect
  return typeof r === 'string' && r.startsWith('/') && !r.startsWith('//') ? r : '/'
}

async function submit() {
  busy.value = true
  error.value = ''
  try {
    await login(email.value.trim(), password.value)
    await router.replace(target())
  } catch (e) {
    error.value = errorText(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <section class="card login">
    <h1>Anmelden</h1>
    <form @submit.prevent="submit">
      <label for="email">E-Mail</label>
      <input id="email" v-model="email" type="email" autocomplete="username" required />
      <label for="password">Passwort</label>
      <input id="password" v-model="password" type="password" autocomplete="current-password" required />
      <div aria-live="polite">
        <p v-if="error" class="error">{{ error }}</p>
      </div>
      <button type="submit" :disabled="busy">{{ busy ? 'Anmelden …' : 'Anmelden' }}</button>
    </form>
  </section>
</template>
