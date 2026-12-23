import { createRouter, createWebHistory, type RouteLocationRaw, type RouteRecordRaw } from 'vue-router'
import { ARCHITECTURES, findArchitecture } from '@/model'

// The architecture the reader was last in, so `/` returns there.
const LAST = 'platform.architecture.last'

function lastArchitecture(): string {
  try {
    const saved = localStorage.getItem(LAST)
    if (saved && findArchitecture(saved)) return saved
  } catch { /* storage unavailable */ }
  return ARCHITECTURES[0]?.id ?? ''
}

const routes: RouteRecordRaw[] = [
  { path: '/', redirect: () => `/${lastArchitecture()}` },
  { path: '/:arch/:module?/:artifact?', name: 'module', component: () => import('@/views/ModuleView.vue') },
  { path: '/:pathMatch(.*)*', redirect: '/' },
]

export const router = createRouter({
  // The base the site was built for (vite's `base`), so the app works under
  // a path such as /platform/ as well as at the root.
  history: createWebHistory(import.meta.env.BASE_URL),
  routes,
})

// Every address ends at a real view: an unknown architecture, module or
// artifact goes to the nearest thing that exists.
router.beforeEach((to): RouteLocationRaw | true => {
  if (to.name !== 'module') return true
  const first = ARCHITECTURES[0]
  const wanted = String(to.params.arch)
  const arch = findArchitecture(wanted)

  if (!arch) {
    // Addresses from before there were several architectures: /<module>/<artifact>.
    const old = first?.modules.find(m => m.id === wanted)
    if (!first || !old) return first ? `/${first.id}` : true
    return { name: 'module', params: { arch: first.id, module: old.id, artifact: to.params.module || undefined }, query: to.query }
  }

  const mod = arch.modules.find(m => m.id === to.params.module)
  if (!mod) return { name: 'module', params: { arch: arch.id, module: arch.modules[0]?.id } }
  if (to.params.artifact && !mod.artifacts.some(a => a.id === to.params.artifact)) {
    return { name: 'module', params: { arch: arch.id, module: mod.id } }
  }
  return true
})

router.afterEach(to => {
  const arch = findArchitecture(String(to.params.arch ?? ''))
  const mod = arch?.modules.find(m => m.id === to.params.module)
  document.title = mod && arch ? `${mod.title} - ${arch.title}` : 'Platform Architecture'
  if (arch) {
    try { localStorage.setItem(LAST, arch.id) } catch { /* ignore */ }
  }
})
