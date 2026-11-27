import { defineConfig, type Plugin } from 'vite'
import vue from '@vitejs/plugin-vue'
import { mkdirSync, writeFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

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

const backend = 'http://127.0.0.1:8080'

export default defineConfig({
  plugins: [vue(), keepDist()],
  server: { proxy: { '/api': backend, '/healthz': backend } },
  preview: { proxy: { '/api': backend, '/healthz': backend } },
  build: { outDir: 'dist', emptyOutDir: true },
})
