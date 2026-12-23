import path from 'node:path'
import vue from '@vitejs/plugin-vue'
import tailwindcss from '@tailwindcss/vite'
import { defineConfig } from 'vite'

// A static app: the architecture model is TypeScript under src/model, so the
// dev server needs no backend and no proxy.
// ARCH_BASE is the path the built site is served under, with a trailing
// slash. The dev server and a plain build use the root; a site that serves
// the viewer under a path sets it, for example ARCH_BASE=/platform/.
export default defineConfig({
  base: process.env.ARCH_BASE ?? '/',
  plugins: [vue(), tailwindcss()],
  resolve: {
    alias: {
      '@': path.resolve(import.meta.dirname, './src'),
    },
    // One copy of each runtime the kit shares with the app.
    dedupe: ['vue', 'pinia', '@vueuse/core', 'reka-ui', '@lucide/vue', 'class-variance-authority', 'clsx', 'tailwind-merge'],
  },
  server: {
    port: 4360,
  },
  build: {
    // The diagram view carries the ELK layout engine, which is about 1.5 MB.
    chunkSizeWarningLimit: 2600,
  },
})
