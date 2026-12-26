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
    // As vite.config.ts: the linked kit uses this app's node_modules,
    // and not the copies in its own, which a checkout that installed the
    // kit too (CI does) also has. Two copies of Vue or of the icons give
    // a mounted view components without an app context.
    preserveSymlinks: true,
    dedupe: ['vue', 'pinia', '@vueuse/core', 'reka-ui', '@lucide/vue', 'class-variance-authority', 'clsx', 'tailwind-merge'],
  },
  test: {
    environment: 'happy-dom',
    include: ['src/**/*.spec.ts'],
    // The kit is raw source under node_modules: transform it, and the
    // icons with it, so that both resolve Vue through the alias above.
    server: { deps: { inline: ['@bboxsys/ui', '@lucide/vue'] } },
  },
})
