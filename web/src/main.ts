import { createApp } from 'vue'
import PrimeVue from 'primevue/config'
import ToastService from 'primevue/toastservice'
import ConfirmationService from 'primevue/confirmationservice'
import App from './App.vue'
import { router } from './router'
import { restoreSession } from './session'
import Base from '@primevue/core/base'
import './theme'
import './style.css' // first: declares the CSS layer order
import 'virtual:primevue-theme.css'
import 'primeicons/primeicons.css'

// With theme 'none' PrimeVue still injects its small core styles; those are in the precompiled CSS too.
Base.isStyleNameLoaded = () => true

// Silent login first, so the router guards know whether a session exists.
// index.html shows a neutral loading text until the app is mounted.
restoreSession().then(() => {
  createApp(App)
    .use(PrimeVue, {
      // The theme is precompiled into the CSS bundle (vite.config.ts), because the server's CSP blocks the
      // <style> tags PrimeVue would inject.
      theme: 'none',
      locale: {
        accept: 'Ja',
        reject: 'Abbrechen',
        emptyMessage: 'Keine Einträge',
      } as any,
    })
    .use(ToastService)
    .use(ConfirmationService)
    .use(router)
    .mount('#app')
})
