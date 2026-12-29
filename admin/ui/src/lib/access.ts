// Who may use what of the console, by the wrappers and the handlers of
// admin/server.go. The server decides at each request; this says it before a
// control is pressed or a page opened.

import table from './adminOperations.json'

// What a page or a control needs. signedIn is any signed-in user, a viewer
// included; write a user who is not a viewer; administrator the
// administrator role in the account (RequireAdmin, or a handler that asks
// for an account administrator); superAdministrator an administrator of the
// ADMIN account (RequireSuperAdmin), who has every other one too; agent an
// agent for itself, and service a service of the installation
// (docs/INSTALLATION.md), which no user is, a super administrator included.
export type Need = 'signedIn' | 'write' | 'administrator' | 'superAdministrator' | 'agent' | 'service'

export interface Caller {
  readonly canWrite: boolean
  readonly canAdminister: boolean
  readonly isSuperAdmin: boolean
}

// refusal is why caller may not do what needs need, or ''.
export function refusal(caller: Caller, need: Need = 'signedIn'): string {
  switch (need) {
    case 'write': return caller.canWrite ? '' : 'Your account is read-only'
    case 'administrator': return caller.canAdminister ? '' : 'Needs an account administrator'
    case 'superAdministrator': return caller.isSuperAdmin ? '' : 'Needs a super administrator'
    case 'agent': return 'An agent calls it for itself'
    case 'service': return 'A service of the installation calls it'
    default: return ''
  }
}

// Who may call each operation of the admin's own API, for the API explorer:
// adminOperations.json, one line for every operation of admin/openapi.json
// under the document's own method and path.
//
// Every line is written BY HAND from the Go source, which the document does
// not repeat: wrappers says what the route is registered with (admin/server.go,
// apikeys.go, telegram.go, ai.go; "open" is a route with no wrapper), and
// handlers names the routes whose handler asks for more than their Bearer
// does. adminOperations.spec.ts fails while a route of the document has no
// line, or a line no route; that a line is right is checked on the Go side,
// where admin/operations_table_test.go calls every route as each of the
// four callers and compares the answers with this table.
export type Wrapper = 'open' | 'Basic' | 'BasicOrBearer' | 'Bearer' | 'BearerViewer' | 'BearerSession' | 'RequireAdmin' | 'RequireSuperAdmin' | 'RequireCapability'

const wrappers = table.wrappers as Record<string, Wrapper>
const handlers = table.handlers as Record<string, Need>

export function operationNeed(method: string, path: string): Need {
  const operation = `${method} ${path}`
  if (Object.hasOwn(handlers, operation)) return handlers[operation]
  switch (Object.hasOwn(wrappers, operation) ? wrappers[operation] : 'Bearer') {
    case 'RequireSuperAdmin': return 'superAdministrator'
    case 'RequireAdmin': return 'administrator'
    case 'RequireCapability': return 'service'
    // Bearer, and an operation the table does not know (a server newer than
    // the console): a viewer reads and does not write.
    case 'Bearer': return ['GET', 'HEAD', 'OPTIONS'].includes(method) ? 'signedIn' : 'write'
    default: return 'signedIn'
  }
}
