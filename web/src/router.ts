import { createRouter, createWebHistory } from 'vue-router'
import { session } from './session'
import LoginView from './views/LoginView.vue'
import SearchView from './views/SearchView.vue'
import UploadView from './views/UploadView.vue'
import LibraryView from './views/LibraryView.vue'
import AdminView from './views/AdminView.vue'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/login', name: 'login', component: LoginView },
    { path: '/', name: 'search', component: SearchView },
    { path: '/upload', name: 'upload', component: UploadView },
    { path: '/library', name: 'library', component: LibraryView },
    { path: '/admin', name: 'admin', component: AdminView, meta: { admin: true } },
    { path: '/:rest(.*)*', redirect: '/' },
  ],
})

router.beforeEach((to) => {
  if (to.name === 'login') return session.user ? '/' : true
  if (!session.user) {
    return { name: 'login', query: to.fullPath === '/' ? {} : { redirect: to.fullPath } }
  }
  if (to.meta.admin && session.user.role !== 'admin') return '/'
  return true
})
