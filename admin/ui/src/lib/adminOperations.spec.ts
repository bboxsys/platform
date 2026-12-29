import { describe, expect, it } from 'vitest'
import document from '../../../openapi.json'
import table from './adminOperations.json'

const METHODS = ['get', 'head', 'options', 'post', 'put', 'patch', 'delete']
const WRAPPERS = ['open', 'Basic', 'BasicOrBearer', 'Bearer', 'BearerViewer', 'BearerSession', 'RequireAdmin', 'RequireSuperAdmin', 'RequireCapability']

const documented = Object.entries(document.paths).flatMap(([path, item]) =>
  Object.keys(item).filter(m => METHODS.includes(m)).map(m => `${m.toUpperCase()} ${path}`))

// The table is written by hand from the Go registrations (access.ts says
// how). A new admin route fails here until it has its line.
describe('adminOperations.json', () => {
  it('has a line for every operation of admin/openapi.json, and no other', () => {
    expect(documented.length).toBeGreaterThan(100)
    const listed = Object.keys(table.wrappers)
    expect(documented.filter(o => !listed.includes(o)), 'operations without a line: add each with the wrapper its Go registration has').toEqual([])
    expect(listed.filter(o => !documented.includes(o)), 'lines for operations the document no longer has').toEqual([])
  })

  it('names a wrapper the server has', () => {
    expect(Object.entries(table.wrappers).filter(([, w]) => !WRAPPERS.includes(w))).toEqual([])
  })

  it('lets a handler ask for more than Bearer alone', () => {
    const wrappers = table.wrappers as Record<string, string>
    for (const [operation, need] of Object.entries(table.handlers)) {
      expect(wrappers[operation], operation).toBe('Bearer')
      expect(['administrator', 'superAdministrator', 'agent', 'service'], operation).toContain(need)
    }
  })

  // The document says which operations take no credentials at all; a line
  // that disagrees is wrong on one side.
  it('calls open what the document takes without a bearer', () => {
    const paths = document.paths as unknown as Record<string, Record<string, { security?: unknown[] }>>
    for (const [operation, wrapper] of Object.entries(table.wrappers)) {
      const [method, path] = operation.split(' ')
      if (!paths[path!]![method!.toLowerCase()]!.security?.length) expect(wrapper, operation).toBe('open')
    }
  })
})
