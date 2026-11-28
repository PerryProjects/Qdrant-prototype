<script setup lang="ts">
import { ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { AnimatePresence, m } from 'motion-v'
import Button from 'primevue/button'
import InputText from 'primevue/inputtext'
import { login } from '../session'
import { errorText } from '../http'
import { cycleTheme, themeIcon, themeLabel, themeMode } from '../theme'

const route = useRoute()
const router = useRouter()
const email = ref('')
const password = ref('')
const reveal = ref(false)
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
  <div class="relative grid min-h-dvh place-items-center py-10">
    <button
      type="button"
      class="absolute right-0 top-[calc(env(safe-area-inset-top)+0.75rem)] grid size-11 place-items-center rounded-full text-surface-500 transition hover:bg-surface-200/70 dark:hover:bg-surface-800"
      :aria-label="`Darstellung: ${themeLabel[themeMode]} (umschalten)`"
      @click="cycleTheme"
    >
      <i :class="themeIcon[themeMode]" aria-hidden="true" />
    </button>

    <m.section
      class="w-full max-w-sm"
      :initial="{ opacity: 0, y: 16 }"
      :animate="{ opacity: 1, y: 0 }"
      :transition="{ duration: 0.4, ease: [0.22, 1, 0.36, 1] }"
    >
      <div class="mb-8 text-center">
        <span class="mx-auto grid size-14 place-items-center rounded-2xl bg-primary text-primary-contrast shadow-lg shadow-primary/30">
          <i class="pi pi-search text-xl" aria-hidden="true" />
        </span>
        <h1 class="mt-5 text-2xl font-semibold tracking-tight">Bei Bildsuche anmelden</h1>
        <p class="muted mt-1 text-sm">Finde deine Bilder mit Worten.</p>
      </div>

      <form class="card flex flex-col gap-4 p-6" novalidate @submit.prevent="submit">
        <div class="flex flex-col gap-1.5">
          <label for="email" class="text-sm font-medium">E-Mail</label>
          <InputText
            id="email"
            v-model="email"
            type="email"
            inputmode="email"
            autocomplete="username"
            autocapitalize="off"
            spellcheck="false"
            required
            class="!h-11"
            :invalid="!!error"
            :aria-describedby="error ? 'login-error' : undefined"
          />
        </div>
        <div class="flex flex-col gap-1.5">
          <label for="password" class="text-sm font-medium">Passwort</label>
          <div class="relative">
            <InputText
              id="password"
              v-model="password"
              :type="reveal ? 'text' : 'password'"
              autocomplete="current-password"
              required
              class="!h-11 w-full !pr-12"
              :invalid="!!error"
              :aria-describedby="error ? 'login-error' : undefined"
            />
            <button
              type="button"
              class="absolute right-0 top-0 grid size-11 place-items-center rounded-lg text-surface-500 hover:text-surface-800 dark:hover:text-surface-200"
              :aria-label="reveal ? 'Passwort verbergen' : 'Passwort anzeigen'"
              :aria-pressed="reveal"
              @click="reveal = !reveal"
            >
              <i :class="reveal ? 'pi pi-eye-slash' : 'pi pi-eye'" aria-hidden="true" />
            </button>
          </div>
        </div>

        <div aria-live="polite">
          <AnimatePresence>
            <m.p
              v-if="error"
              id="login-error"
              class="flex items-start gap-2 rounded-xl bg-red-50 px-3 py-2.5 text-sm text-red-700 dark:bg-red-400/10 dark:text-red-300"
              :initial="{ opacity: 0, height: 0 }"
              :animate="{ opacity: 1, height: 'auto' }"
              :exit="{ opacity: 0, height: 0 }"
            >
              <i class="pi pi-exclamation-circle mt-0.5" aria-hidden="true" />
              {{ error }}
            </m.p>
          </AnimatePresence>
        </div>

        <Button
          type="submit"
          label="Anmelden"
          class="!h-11"
          :loading="busy"
          :disabled="!email || !password"
        />
      </form>
    </m.section>
  </div>
</template>
