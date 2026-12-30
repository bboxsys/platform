import type { APIKeyInput, APIKeyView } from '../types/admin'
import type { Tone } from '../theme/tone'
import { fmtDay } from './format'

// What an API key may be, and how one reads in a list. The limits are the
// admin server's (admin/apikeys.go), which checks them again.

export const API_KEY_MAX_NAME = 64
export const API_KEY_MAX_DAYS = 3650
// How long before its expiry a key is said to expire soon.
export const API_KEY_SOON_DAYS = 14

// Whose keys ApiKeysCard shows. accountId is for a super administrator: the
// account to work on instead of its own.
export type APIKeyOwner =
  | { kind: 'me' }
  | { kind: 'service'; id: string; accountId?: string }
  | { kind: 'account'; accountId?: string }

// The create dialog's fields. days is text, so that what is not a number is
// refused rather than read as no expiry.
export interface APIKeyForm {
  name: string
  days: string
  readOnly: boolean
  // The services the key is good at; none is every service.
  services?: string[]
}

export function emptyAPIKeyForm(readOnly = false): APIKeyForm & { services: string[] } {
  return { name: '', days: '', readOnly, services: [] }
}

// The printable characters the server takes: letters, marks, numbers,
// punctuation, symbols and the plain space.
const PRINTABLE = /^[\p{L}\p{M}\p{N}\p{P}\p{S} ]+$/u

// validateAPIKeyName says what is wrong with a name, or null. Length is
// counted in characters, as the server counts it.
export function validateAPIKeyName(name: string): string | null {
  const n = name.trim()
  if (!n) return 'A name is required.'
  if ([...n].length > API_KEY_MAX_NAME) return `The name is at most ${API_KEY_MAX_NAME} characters.`
  if (!PRINTABLE.test(n)) return 'The name has a character that cannot be printed.'
  return null
}

// validateAPIKeyDays says what is wrong with an expiry, or null. Empty and 0
// are no expiry.
export function validateAPIKeyDays(days: string): string | null {
  const d = days.trim()
  if (!d) return null
  if (!/^\d+$/.test(d) || Number(d) > API_KEY_MAX_DAYS) {
    return `The expiry is a whole number of days, 0 (no expiry) to ${API_KEY_MAX_DAYS}.`
  }
  return null
}

// apiKeyInput is the request body of a form both checks accept. What is not
// set is left out.
export function apiKeyInput(form: APIKeyForm): APIKeyInput {
  const days = Number(form.days.trim() || 0)
  return {
    name: form.name.trim(),
    ...(days > 0 ? { expires_in_days: days } : {}),
    ...(form.readOnly ? { read_only: true } : {}),
    ...(form.services?.length ? { services: [...form.services] } : {}),
  }
}

export type APIKeyExpiryState = 'never' | 'active' | 'soon' | 'expired'

export interface APIKeyExpiry {
  state: APIKeyExpiryState
  tone: Tone
  // The state in words; '' for a key that is neither expired nor about to.
  label: string
  // The day it expires, or 'Never'.
  day: string
}

// apiKeyExpiry reads a key's expiry at now. A key stops at the instant of
// expires_at, as on the server.
export function apiKeyExpiry(key: Pick<APIKeyView, 'expires_at'>, now: number = Date.now()): APIKeyExpiry {
  const at = key.expires_at ? Date.parse(key.expires_at) : NaN
  if (Number.isNaN(at)) return { state: 'never', tone: 'muted', label: '', day: 'Never' }
  const day = fmtDay(at)
  if (at <= now) return { state: 'expired', tone: 'bad', label: 'Expired', day }
  if (at - now <= API_KEY_SOON_DAYS * 86_400_000) return { state: 'soon', tone: 'warn', label: 'Expires soon', day }
  return { state: 'active', tone: 'good', label: '', day }
}

// apiKeyServiceLabel is a service's name in words: knowledge_service is
// Knowledge, model_gateway is Model gateway.
export function apiKeyServiceLabel(name: string): string {
  const words = name.replace(/_service$/, '').replace(/_/g, ' ')
  return words.charAt(0).toUpperCase() + words.slice(1)
}

export const API_KEY_EVERY_SERVICE = 'Every service'

export function apiKeyServices(key: Pick<APIKeyView, 'services'>): string {
  return key.services?.length ? key.services.map(apiKeyServiceLabel).join(', ') : API_KEY_EVERY_SERVICE
}

export function apiKeyAccess(key: Pick<APIKeyView, 'read_only'>): { tone: Tone; label: string } {
  return key.read_only ? { tone: 'muted', label: 'Read only' } : { tone: 'default', label: 'Read and write' }
}
