import type { Tone } from '@bboxsys/ui'
import type { ServiceProcess } from '@/api/admin'

// The processes of an installation beside the one that hosts the admin
// server (docs/INSTALLATION.md): what their state is, and the command that
// pairs one. Pure.

// A process reports every 15 s. One that was not heard from for this long is
// silent.
export const SILENT_AFTER_MS = 2 * 60_000

export interface ProcessState {
  tone: Tone
  label: string
  title: string
}

// processState is a process's state at now. The admin server keeps the time
// of a report in memory: after its own start a process that joined before
// has none yet, which is not silence.
export function processState(p: ServiceProcess, now: number): ProcessState {
  if (!p.kind) return { tone: 'default', label: 'Here', title: 'Identities of the process that hosts this admin server' }
  const reported = Date.parse(p.reported_at ?? '')
  if (Number.isNaN(reported)) {
    return p.joined_at
      ? { tone: 'warn', label: 'No report', title: 'It joined, and has not reported since the admin server started' }
      : { tone: 'muted', label: 'Not joined', title: p.kind === 'host' ? 'No host has paired as this process' : 'No pod has signed in as this process' }
  }
  if (now - reported > SILENT_AFTER_MS) return { tone: 'bad', label: 'Silent', title: 'It has not reported for more than 2 minutes' }
  return { tone: 'good', label: 'Reporting', title: 'It reports every 15 seconds' }
}

// pairs says whether a process gets its credentials with a pairing token.
export function pairs(p: ServiceProcess): boolean {
  return p.kind === 'host'
}

export function kindLabel(p: ServiceProcess): string {
  switch (p.kind) {
    case 'host': return 'Host'
    case 'kubernetes': return 'Kubernetes'
    default: return 'Admin server'
  }
}

// serviceCommand is the product's server binary, for the command that pairs
// a process: its agent's name without -agent.
export function serviceCommand(agentCommand: string): string {
  return agentCommand.replace(/-agent$/, '')
}

export function pairCommand(agentCommand: string, token: string): string {
  return `${serviceCommand(agentCommand)} service pair ${token}`
}
