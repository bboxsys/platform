import path from 'node:path'
import vue from '@vitejs/plugin-vue'
import { defineConfig } from 'vitest/config'

export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: {
      '@': path.resolve(import.meta.dirname, './src'),
      // With the compiler: the specs write templates of their own.
      vue: 'vue/dist/vue.esm-bundler.js',
    },
    // As vite.config.ts: the linked kit uses this app's node_modules.
    preserveSymlinks: true,
  },
  test: {
    environment: 'happy-dom',
    include: ['src/**/*.spec.ts'],
    // The kit is raw source under node_modules: transform it.
    server: { deps: { inline: ['@bboxsys/ui'] } },
  },
})
