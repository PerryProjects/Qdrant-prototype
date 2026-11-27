import { createApp } from 'vue'
import App from './App.vue'
import { router } from './router'
import { restoreSession } from './session'
import './style.css'

// Silent login first, so the router guards know whether a session exists.
// index.html shows a neutral loading text until the app is mounted.
restoreSession().then(() => {
  createApp(App).use(router).mount('#app')
})
