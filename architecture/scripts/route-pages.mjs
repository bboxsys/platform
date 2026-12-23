// Writes a copy of index.html at every address the app can be opened at, so
// a static host answers a deep link (/platform/admin/identities) with the app instead
// of a 404. Runs after `vite build`; no host-specific rewrite rule is needed.
//
// The addresses come from the model itself, loaded through vite so that the
// model's TypeScript and path aliases resolve as they do in the app.
import { copyFile, mkdir } from 'node:fs/promises'
import path from 'node:path'
import { createServer } from 'vite'

const root = path.resolve(import.meta.dirname, '..')
const dist = path.join(root, 'dist')
const index = path.join(dist, 'index.html')

const vite = await createServer({ root, appType: 'custom', logLevel: 'error', server: { middlewareMode: true } })
let routes
try {
  const { ARCHITECTURES } = await vite.ssrLoadModule('/src/model/index.ts')
  routes = ARCHITECTURES.flatMap(a => [
    a.id,
    ...a.modules.flatMap(m => [`${a.id}/${m.id}`, ...m.artifacts.map(v => `${a.id}/${m.id}/${v.id}`)]),
  ])
} finally {
  await vite.close()
}

for (const route of routes) {
  const dir = path.join(dist, route)
  await mkdir(dir, { recursive: true })
  await copyFile(index, path.join(dir, 'index.html'))
}
// Anything else under the app's path (an old link, a typo) still gets the
// app, which sends it to the nearest real view.
await copyFile(index, path.join(dist, '404.html'))

console.log(`route pages: ${routes.length} written`)
