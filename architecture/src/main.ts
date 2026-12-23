import { createApp } from 'vue'
import App from './App.vue'
import { router } from './router'
import { problems } from './model'
import './style.css'

// A mistyped id in the model would otherwise show up as a missing node.
if (import.meta.env.DEV) {
  for (const p of problems()) console.warn(`[model] ${p}`)
}

createApp(App).use(router).mount('#app')
