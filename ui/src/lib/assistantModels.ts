import type { AICredentialRef } from '../types/admin'

// The assistant's model picker: how a model the status lists is labelled,
// and how the list is grouped. The platform's ai/instance offers the model
// gateway's aliases (provider "gateway", named and modelled after the
// alias) and, beside them, the caller's model credentials from the vault;
// see the model gateway in platform docs/AI.md. Keep the two in step.

// The local storage key of the model a new conversation starts on, per
// assistant (its service): the model chosen last in the picker.
export const MODEL_STORAGE_PREFIX = 'bboxsys.assistant.model.'

// The provider of a model the model gateway serves.
export const GATEWAY_PROVIDER = 'gateway'

// A model's label: its model id, with the credential's name when that
// says more. A gateway alias is its own name, so it is the id alone.
export function modelOptionLabel(m: AICredentialRef): string {
  const id = m.model || m.provider
  return m.name && m.name !== id ? `${id} (${m.name})` : id
}

export interface ModelGroup {
  // The group's heading; '' when the list holds one kind only.
  label: string
  models: AICredentialRef[]
}

export const GATEWAY_GROUP = 'Gateway'
export const CREDENTIALS_GROUP = 'Credentials'

// The models in groups: one unlabelled group when they are all of one
// kind, else the gateway's aliases and the credentials, each in the
// status's order, the group of the first model (the default) first.
export function modelGroups(models: AICredentialRef[]): ModelGroup[] {
  const gateway = models.filter(m => m.provider === GATEWAY_PROVIDER)
  const credentials = models.filter(m => m.provider !== GATEWAY_PROVIDER)
  if (gateway.length === 0 || credentials.length === 0) return models.length ? [{ label: '', models }] : []
  const groups = [
    { label: GATEWAY_GROUP, models: gateway },
    { label: CREDENTIALS_GROUP, models: credentials },
  ]
  return models[0]?.provider === GATEWAY_PROVIDER ? groups : groups.reverse()
}

// Whether switching an open session to the model target needs a new
// session: the server keeps a conversation with the provider kind that
// wrote it, so once a session has messages (stored, or sent in this run
// and not reloaded yet) it moves only to a model of its own kind. A
// session with none takes any kind, and a model whose kind the server
// does not say (an older server) is left to the server to decide.
export function needsNewSession(
  target: AICredentialRef | undefined,
  session: { provider?: string; messages?: unknown[]; message_count?: number } | null | undefined,
  unsaved = 0,
): boolean {
  if (!target?.kind || !session?.provider) return false
  if (target.kind === session.provider) return false
  const messages = (session.messages?.length ?? session.message_count ?? 0) + unsaved
  return messages > 0
}
