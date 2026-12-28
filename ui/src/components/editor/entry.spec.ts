// The editor is an entry of its own because an app resolves everything its
// imports reach, at type-check and at build time, dynamic imports included:
// one path from the root barrel to CodeMirror or Mermaid would make every
// app install them. These tests walk the imports as a build does.
import { existsSync, readFileSync, statSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { describe, expect, it } from 'vitest'

const SRC = resolve(import.meta.dirname, '../..')
const pkg = JSON.parse(readFileSync(resolve(SRC, '../package.json'), 'utf8')) as {
  exports: Record<string, unknown>
  dependencies?: Record<string, string>
  peerDependencies: Record<string, string>
  peerDependenciesMeta: Record<string, { optional?: boolean }>
}

// import ... from 'x', export ... from 'x', import 'x' and import('x'),
// types too: the type checker resolves those.
const IMPORT = /(?:\bfrom|\bimport)\s*\(?\s*['"]([^'"\n]+)['"]/g

function fileOf(from: string, spec: string): string {
  const base = resolve(dirname(from), spec)
  const hit = [base, `${base}.ts`, `${base}/index.ts`].find(f => existsSync(f) && statSync(f).isFile())
  if (!hit) throw new Error(`${from} imports ${spec}, which is no file`)
  return hit
}

// The packages an entry reaches, by the file that names each, and the files.
function reach(entry: string) {
  const files = new Set<string>()
  const packages = new Map<string, string>()
  const todo = [resolve(SRC, entry)]
  for (let f = todo.pop(); f; f = todo.pop()) {
    if (files.has(f)) continue
    files.add(f)
    for (const [, spec] of readFileSync(f, 'utf8').matchAll(IMPORT)) {
      if (spec!.startsWith('.')) todo.push(fileOf(f, spec!))
      else packages.set(spec!.split('/').slice(0, spec!.startsWith('@') ? 2 : 1).join('/'), f)
    }
  }
  return { files, packages }
}

const EDITOR_ONLY = /^(?:@codemirror\/|@lezer\/|codemirror$|mermaid$)/

describe('the root barrel', () => {
  it('reaches no file of the editor and none of its packages', () => {
    const { files, packages } = reach('index.ts')
    expect(files.size).toBeGreaterThan(50)
    expect([...files].filter(f => f.includes('/components/editor/'))).toEqual([])
    expect([...packages].filter(([name]) => EDITOR_ONLY.test(name))).toEqual([])
  })
})

describe('@bboxsys/ui/editor', () => {
  it('is an entry of the package', () => {
    expect(pkg.exports['./editor']).toBe('./src/components/editor/index.ts')
  })

  it('has every package it reaches as a peer, the editor\'s own optional', () => {
    const { packages } = reach('components/editor/index.ts')
    expect([...packages.keys()].filter(name => EDITOR_ONLY.test(name)).length).toBeGreaterThan(8)
    expect(pkg.dependencies).toBeUndefined()
    for (const name of packages.keys()) {
      expect(pkg.peerDependencies[name], name).toBeDefined()
      expect(pkg.peerDependenciesMeta[name]?.optional ?? false, name).toBe(EDITOR_ONLY.test(name))
    }
  })

  it('names no optional peer it does not use', () => {
    const { packages } = reach('components/editor/index.ts')
    const declared = Object.keys(pkg.peerDependencies).filter(name => EDITOR_ONLY.test(name))
    expect(declared.filter(name => !packages.has(name))).toEqual([])
  })
})
