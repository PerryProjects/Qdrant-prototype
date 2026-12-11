import { defineConfig, type Plugin } from 'vite'
import vue from '@vitejs/plugin-vue'
import tailwindcss from '@tailwindcss/vite'
import { mkdirSync, writeFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { Preset } from './src/preset.ts'

// Vite empties dist/ on every build; the Go side embeds it with
// `//go:embed all:dist`, which needs the directory to be non-empty.
function keepDist(): Plugin {
  return {
    name: 'keep-dist',
    apply: 'build',
    closeBundle() {
      const dir = fileURLToPath(new URL('./dist', import.meta.url))
      mkdirSync(dir, { recursive: true })
      writeFileSync(`${dir}/.gitkeep`, '')
    },
  }
}

// The Go server sends `style-src 'self'`, which blocks the <style> tags PrimeVue's styled mode injects at runtime.
// So the theme (Aura preset + used component styles) is rendered to plain CSS here and bundled as a normal
// stylesheet; at runtime PrimeVue runs with theme 'none' (see main.ts). Add a component's style here when you
// start using a new PrimeVue component.
const STYLED = [
  '@primevue/core/basecomponent/style',
  '@primevue/icons/baseicon/style',
  'primevue/button/style',
  'primevue/inputtext/style',
  'primevue/toast/style',
  'primevue/dialog/style',
  'primevue/confirmdialog/style',
  'primevue/skeleton/style',
  'primevue/drawer/style',
  'primevue/toggleswitch/style',
  'primevue/popover/style',
  'primevue/select/style',
]

function primevueThemeCss(): Plugin {
  const id = 'virtual:primevue-theme.css'
  return {
    name: 'primevue-theme-css',
    resolveId: (source) => (source === id ? `\0${id}` : undefined),
    async load(resolved) {
      if (resolved !== `\0${id}`) return
      const { Theme } = await import('@primeuix/styled')
      const BaseStyle: any = (await import('@primevue/core/base/style')).default
      Theme.setTheme({
        preset: Preset,
        options: { darkModeSelector: '.app-dark', cssLayer: { name: 'primevue', order: 'theme, base, primevue' } },
      })
      const strip = (s = '') => s.replace(/<style[^>]*>/g, '').replace(/<\/style>/g, '\n')
      // Same layer order as style.css, in case this file is loaded first.
      let css = '@layer theme, base, primevue, components, utilities;\n'
      css += strip(BaseStyle.getCommonThemeStyleSheet()) + strip(BaseStyle.getThemeStyleSheet()) + strip(BaseStyle.getStyleSheet())
      for (const mod of STYLED) {
        const s: any = (await import(mod)).default
        css += strip(s.getStyleSheet()) + strip(s.getThemeStyleSheet())
      }
      return css
    },
  }
}

const backend = process.env.VITE_BACKEND ?? 'http://127.0.0.1:8080'

export default defineConfig({
  plugins: [vue(), tailwindcss(), primevueThemeCss(), keepDist()],
  server: { proxy: { '/api': backend, '/healthz': backend } },
  preview: { proxy: { '/api': backend, '/healthz': backend } },
  build: { outDir: 'dist', emptyOutDir: true },
})
