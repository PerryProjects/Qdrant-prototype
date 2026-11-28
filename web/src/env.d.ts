/// <reference types="vite/client" />
declare module '@primevue/core/base' {
  const Base: { isStyleNameLoaded: (name: string) => boolean }
  export default Base
}
declare module '*.vue' {
  import type { DefineComponent } from 'vue'
  const component: DefineComponent<object, object, unknown>
  export default component
}
