import { describe, expect, it } from 'vitest'
import { operationNeed, refusal, type Caller, type Need } from './access'

const viewer: Caller = { canWrite: false, canAdminister: false, isSuperAdmin: false }
const user: Caller = { canWrite: true, canAdminister: false, isSuperAdmin: false }
const administrator: Caller = { canWrite: true, canAdminister: true, isSuperAdmin: false }
const superAdministrator: Caller = { canWrite: true, canAdminister: true, isSuperAdmin: true }

describe('refusal', () => {
  it('lets each caller do what it may and says why not otherwise', () => {
    const needs: Need[] = ['signedIn', 'write', 'administrator', 'superAdministrator', 'agent', 'service']
    const refused = (c: Caller) => needs.filter(n => refusal(c, n))
    expect(refused(viewer)).toEqual(['write', 'administrator', 'superAdministrator', 'agent', 'service'])
    expect(refused(user)).toEqual(['administrator', 'superAdministrator', 'agent', 'service'])
    expect(refused(administrator)).toEqual(['superAdministrator', 'agent', 'service'])
    expect(refused(superAdministrator)).toEqual(['agent', 'service'])
    expect(refusal(viewer, 'write')).toBe('Your account is read-only')
    expect(refusal(user, 'administrator')).toBe('Needs an account administrator')
    expect(refusal(administrator, 'superAdministrator')).toBe('Needs a super administrator')
  })

  it('needs a sign-in alone when nothing is said', () => {
    expect(refusal(viewer)).toBe('')
  })
})

describe('operationNeed', () => {
  it.each<[string, string, Need]>([
    // The caller's own record, not an administrator's /users/{userID}.
    ['GET', '/api/v1/users/me', 'signedIn'],
    ['GET', '/api/v1/users/{userID}', 'administrator'],
    ['POST', '/api/v1/users/me/credentials', 'signedIn'],
    ['POST', '/api/v1/apikeys', 'signedIn'],
    // Bearer: a viewer reads and does not write.
    ['GET', '/api/v1/apitokens', 'signedIn'],
    ['POST', '/api/v1/apitokens', 'write'],
    // A conversation is open to a viewer whatever its method.
    ['POST', '/api/v1/ai/sessions', 'signedIn'],
    ['POST', '/mcp', 'signedIn'],
    // The same path by method.
    ['GET', '/api/v1/services', 'administrator'],
    ['POST', '/api/v1/services', 'superAdministrator'],
    // Bearer routes whose handler asks for more.
    ['GET', '/api/v1/secrets', 'administrator'],
    ['GET', '/api/v1/telegram/links', 'superAdministrator'],
    ['DELETE', '/api/v1/users/{id}/totp', 'administrator'],
    ['POST', '/api/v1/agents/me/status', 'agent'],
    // What a capability opens is a service's alone.
    ['PUT', '/api/v1/managed-agents/{account}/{name}', 'service'],
    ['GET', '/api/v1/ai/upstream-keys/{name}', 'service'],
  ])('%s %s needs %s', (method, path, need) => {
    expect(operationNeed(method, path)).toBe(need)
  })

  it('takes an operation it does not know for a Bearer route', () => {
    expect(operationNeed('GET', '/api/v1/later')).toBe('signedIn')
    expect(operationNeed('POST', '/api/v1/later')).toBe('write')
    expect(operationNeed('GET', 'constructor')).toBe('signedIn')
  })
})
