import { createRouter, createWebHistory } from 'vue-router'
import { session } from './session'

declare module 'vue-router' {
  interface RouteMeta {
    title?: string
    admin?: boolean
  }
}

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/login', name: 'login', component: () => import('./views/LoginView.vue'), meta: { title: 'Anmelden' } },
    { path: '/', name: 'search', component: () => import('./views/SearchView.vue'), meta: { title: 'Suche' } },
    { path: '/templates', name: 'templates', component: () => import('./views/TemplatesView.vue'), meta: { title: 'Vorlagen' } },
    {
      path: '/templates/groups/:id(\\d+)?',
      name: 'templates-groups',
      component: () => import('./views/TemplateGroupsView.vue'),
      meta: { title: 'Vorlagen-Gruppen' },
    },
    {
      path: '/templates/compare/:a/:b',
      name: 'templates-compare',
      component: () => import('./views/TemplateCompareView.vue'),
      meta: { title: 'Vorlagen vergleichen' },
    },
    {
      path: '/templates/duplicates',
      name: 'templates-duplicates',
      component: () => import('./views/TemplateDuplicatesView.vue'),
      meta: { title: 'Doppelte Vorlagen' },
    },
    { path: '/boards', name: 'boards', component: () => import('./views/BoardsView.vue'), meta: { title: 'Boards' } },
    {
      path: '/boards/:id',
      name: 'boards-detail',
      component: () => import('./views/BoardView.vue'),
      meta: { title: 'Board' },
    },
    { path: '/upload', name: 'upload', component: () => import('./views/UploadView.vue'), meta: { title: 'Hochladen' } },
    { path: '/library', name: 'library', component: () => import('./views/LibraryView.vue'), meta: { title: 'Bibliothek' } },
    {
      path: '/admin',
      name: 'admin',
      component: () => import('./views/AdminView.vue'),
      meta: { title: 'Administration', admin: true },
    },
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

router.afterEach((to) => {
  const q = typeof to.query.q === 'string' && to.query.q ? `„${to.query.q}“` : to.meta.title
  document.title = q ? `${q} · Bildsuche` : 'Bildsuche'
})
