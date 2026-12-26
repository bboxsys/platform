<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ChevronDownIcon, ChevronRightIcon, PencilIcon, PlusIcon, SendIcon, SquareIcon, Trash2Icon, WrenchIcon } from '@lucide/vue'
import type { AICredentialRef, AIEvent, AISession, AISessionInput, AISessionSummary, AIStatus, AIToolCall, AIToolResult, AIUsage } from '../../types/admin'
import { useStorage } from '@vueuse/core'
import type { AssistantApi } from '../../lib/assistantApi'
import { errorMessage, useAsync } from '../../composables/useAsync'
import { fmtInt, fmtRelative } from '../../lib/format'
import { Button } from '../../ui/button'
import { Input } from '../../ui/input'
import { Textarea } from '../../ui/textarea'
import { Select, SelectContent, SelectGroup, SelectItem, SelectLabel, SelectTrigger, SelectValue } from '../../ui/select'
import { MODEL_STORAGE_PREFIX, modelGroups, modelOptionLabel, needsNewSession } from '../../lib/assistantModels'
import AppNotice from '../AppNotice.vue'
import ConfirmDialog from '../ConfirmDialog.vue'
import AssistantMarkdown, { type AssistantBlocks } from './AssistantMarkdown.vue'

// A conversation with ONE assistant: its sessions, the transcript of the
// open one with tool calls and results inline (collapsed), the streamed
// run in progress, token usage, the model picker, and the composer. The host picks the
// assistant (the api prop is bound to it) and keys this component by that
// choice, so a switch remounts it and no reply can land in another
// assistant's store. Two layouts share every piece of state: `page` lists
// the sessions in a sidebar (the admin console's Assistant page), `panel`
// keeps them in a dropdown above the transcript (a drawer or inspector).
//
// With sessionRef the chat holds one conversation, the one tied to a thing
// of the host's (a note, say): it opens the newest session with that ref,
// creates one with it at the first message, and shows no session list,
// new or delete control. context, when given, is read at each send and
// goes to the model before the prompt without showing in the transcript.
// toolCall hands the host each tool call of a live run as it arrives, so
// a tool the host itself carries out (an edit of the open note) can act.
// blocks names the host's components for fenced blocks of its own languages
// in a reply (a map, say), and link hands the host a click on a link of a
// reply, to send an address of its own app through its router.
const props = withDefaults(defineProps<{
  api: AssistantApi
  layout?: 'page' | 'panel'
  // Names the assistant in the composer's placeholder.
  serviceLabel?: string
  // The one conversation this chat holds: the session with this ref.
  sessionRef?: string
  // The title a session created for sessionRef gets.
  sessionTitle?: string
  // Read at each send; a non-empty answer goes as the message's context.
  context?: () => string
  // The host's components for fenced blocks of a reply, by language tag
  // (AssistantBlocks).
  blocks?: AssistantBlocks
}>(), { layout: 'page', serviceLabel: '', sessionRef: '', sessionTitle: '' })

const emit = defineEmits<{
  // A failure worth a toast; the host shows it the way its app does.
  error: [message: string]
  // A tool call of a live run, once per call as it arrives; never one of a
  // stored session.
  toolCall: [call: AIToolCall]
  // The session opened or created, so the host can tie it elsewhere later
  // (sessions.update(id, { ref })).
  session: [id: string]
  // A plain click on a link of a reply; event.preventDefault() takes it
  // over, else it opens in a new tab.
  link: [href: string, event: MouseEvent]
}>()

// Anything in flight: the host disables its assistant picker on it so a
// switch never races a request made on the previous assistant.
const busy = defineModel<boolean>('busy', { default: false })

// One row of the transcript. A stored session is flattened into these; the
// run in progress appends more as events arrive and is replaced by the
// stored session once the run ends.
type Item =
  | { kind: 'user'; key: string; text: string }
  | { kind: 'assistant'; key: string; text: string }
  | { kind: 'thinking'; key: string; text: string }
  | { kind: 'tool'; key: string; call: AIToolCall; result?: AIToolResult }
  | { kind: 'note'; key: string; text: string; error?: boolean }

const status = useAsync(() => props.api.status(), null as AIStatus | null)
const sessions = useAsync(
  () => (props.sessionRef ? props.api.sessions.list({ ref: props.sessionRef }) : props.api.sessions.list()),
  [] as AISessionSummary[],
)
// One conversation, chosen by the host's ref: no list, no new or delete.
const single = computed(() => !!props.sessionRef)
const current = ref<AISession | null>(null)
const loadingSession = ref(false)

// The run in progress.
const live = ref<Item[]>([])
const liveUsage = ref<AIUsage | null>(null)
const sending = ref(false)
let controller: AbortController | null = null
let seq = 0
// Bumped when sessionRef changes: whatever was in flight for the old ref
// lands nowhere.
let epoch = 0
// The tool calls of the run in progress already handed to toolCall.
let announced = new Set<string>()

const draft = ref('')
const expanded = ref(new Set<string>())
const transcript = ref<HTMLElement | null>(null)

// The newest of a ref's sessions, by when it last changed.
function newestOf(list: AISessionSummary[]): AISessionSummary | undefined {
  return [...list].sort((a, b) => (a.updated_at < b.updated_at ? 1 : a.updated_at > b.updated_at ? -1 : 0))[0]
}

async function load() {
  const mine = epoch
  await sessions.run()
  if (mine !== epoch) return
  if (single.value && sessions.error.value) emit('error', sessions.error.value)
  const newest = single.value ? newestOf(sessions.data.value) : sessions.data.value[0]
  if (newest) select(newest.id)
}

onMounted(() => {
  status.run()
  void load()
})
onBeforeUnmount(() => controller?.abort())

// Another ref is another conversation: a run of the old one is stopped
// and nothing of it is shown.
watch(() => props.sessionRef, () => {
  epoch++
  controller?.abort()
  controller = null
  sending.value = false
  loadingSession.value = false
  current.value = null
  live.value = []
  liveUsage.value = null
  void load()
})

// A model switch in flight on the open session.
const switching = ref(false)

watch(() => sending.value || loadingSession.value || switching.value || status.loading.value || sessions.loading.value, v => { busy.value = v }, { immediate: true })

const ready = computed(() => !!status.data.value?.enabled && !!status.data.value?.model)
const unconfigured = computed(() => status.data.value !== null && !status.loading.value && !ready.value)

// Which model credential a new session is created on. The status lists
// every credential the caller may name, the server's default first. The
// model chosen last is kept in local storage per assistant (its service),
// so a new conversation starts on it after a reload too; a stale choice
// (a credential deleted since, or never offered here) falls back to the
// server's default.
const models = computed(() => status.data.value?.models ?? [])
const chosenModel = useStorage<string>(`${MODEL_STORAGE_PREFIX}${props.api.service}`, '')
const newSessionModel = computed(() => {
  const list = models.value
  if (chosenModel.value && list.some(m => m.name === chosenModel.value)) return chosenModel.value
  return list[0]?.name ?? ''
})

// The model picker, one select in the footer: before a session exists it
// chooses the model of the next one; with a session open it switches that
// session's model from the next message on. It always shows the open
// session's credential. One the status does not list (a session made
// before the picker, or on a credential removed since) shows as a disabled
// entry of its own rather than as another model.
const UNLISTED_MODEL = '__session_model__'
// The credential being switched to, shown until the server answers.
const pendingModel = ref<string | null>(null)

// The gateway's aliases and the vault's credentials, each under a heading
// when the list holds both.
const groupedModels = computed(() => modelGroups(models.value))

const unlistedModel = computed<AICredentialRef | null>(() => {
  const s = current.value
  if (!s || models.value.some(m => m.name === s.credential)) return null
  return { name: s.credential ?? '', provider: s.provider, model: s.model }
})

const pickerValue = computed(() => {
  if (pendingModel.value !== null) return pendingModel.value
  const s = current.value
  if (!s) return newSessionModel.value
  return unlistedModel.value ? UNLISTED_MODEL : (s.credential ?? '')
})

async function chooseModel(v: string) {
  if (!v || v === UNLISTED_MODEL) return
  const s = current.value
  if (!s) {
    chosenModel.value = v
    return
  }
  if (v === s.credential || sending.value || switching.value) return
  // A conversation stays with the provider kind that wrote it: a model of
  // another kind starts a new session, once the owner agrees.
  const target = models.value.find(m => m.name === v)
  const unsaved = live.value.filter(i => i.kind === 'user').length
  if (needsNewSession(target, s, unsaved)) {
    pendingNewModel.value = target ?? null
    newSessionOpen.value = true
    return
  }
  switching.value = true
  pendingModel.value = v
  try {
    const u = await props.api.sessions.update(s.id, { credential: v })
    const change = { credential: u.credential || v, provider: u.provider || s.provider, model: u.model || s.model }
    if (current.value?.id === s.id) current.value = { ...current.value, ...change }
    sessions.data.value = sessions.data.value.map(x => (x.id === s.id ? { ...x, ...change } : x))
    // The next new session starts on the model chosen last.
    chosenModel.value = v
  } catch (e) {
    emit('error', errorMessage(e))
  } finally {
    pendingModel.value = null
    switching.value = false
  }
}

// The stored transcript: assistant tool calls paired with the results the
// next user message carried back.
const stored = computed<Item[]>(() => {
  const out: Item[] = []
  const calls = new Map<string, Extract<Item, { kind: 'tool' }>>()
  const msgs = current.value?.messages ?? []
  msgs.forEach((m, i) => {
    if (m.role === 'assistant') {
      if (m.text) out.push({ kind: 'assistant', key: `m${i}`, text: m.text })
      for (const c of m.tool_calls ?? []) {
        const item: Extract<Item, { kind: 'tool' }> = { kind: 'tool', key: `c${c.id}`, call: c }
        calls.set(c.id, item)
        out.push(item)
      }
      return
    }
    for (const r of m.tool_results ?? []) {
      const item = calls.get(r.id)
      if (item) item.result = r
      else out.push({ kind: 'tool', key: `r${r.id}`, call: { id: r.id, name: r.name, input: null }, result: r })
    }
    if (m.text) out.push({ kind: 'user', key: `m${i}`, text: m.text })
  })
  return out
})

const items = computed(() => [...stored.value, ...live.value])

// The reply still streaming in: its unfinished chart block shows a
// placeholder rather than a parse error.
function isStreaming(it: Item): boolean {
  return sending.value && live.value.at(-1) === it
}

// A reply with a chart or a host's block takes the full width of the
// transcript so the drawing has room; a text-only reply hugs its content
// like a chat bubble.
const wideFence = computed(() => {
  const langs = ['echarts', ...Object.keys(props.blocks ?? {})].map(l => l.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'))
  return new RegExp(`(?:\`{3,}|~{3,})\\s*(?:${langs.join('|')})(?![\\w-])`, 'i')
})
function isWide(text: string): boolean {
  return wideFence.value.test(text)
}

const usage = computed<AIUsage>(() => {
  const u = { input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0, ...current.value?.usage }
  const l = liveUsage.value
  if (l) {
    u.input_tokens += l.input_tokens
    u.output_tokens += l.output_tokens
    u.cache_read_tokens += l.cache_read_tokens
    u.cache_write_tokens += l.cache_write_tokens
  }
  return u
})

watch(() => [items.value.length, live.value.at(-1)?.kind === 'assistant' ? (live.value.at(-1) as { text: string }).text.length : 0], async () => {
  await nextTick()
  const el = transcript.value
  if (el) el.scrollTop = el.scrollHeight
})

// A session's name: its title; one with neither a title nor a message
// yet is a new conversation, and one with messages but no title Untitled.
function titleOf(s: { title?: string; message_count?: number; messages?: unknown[] }): string {
  const t = s.title?.trim()
  if (t) return t
  return (s.message_count ?? s.messages?.length ?? 0) > 0 ? 'Untitled' : 'New conversation'
}

// Renaming a session: the pencil (or a double-click on the title in the
// page layout) swaps the title for an input; Enter or leaving the field
// saves, Escape cancels. A session is also named after its first message
// when it has no title yet, so one made with "New session" does not stay
// "Untitled".
const renamingID = ref<string | null>(null)
const renameDraft = ref('')
const renameInput = ref<HTMLElement | null>(null)

async function startRename(s: { id: string; title?: string }) {
  if (sending.value) return
  renamingID.value = s.id
  renameDraft.value = s.title ?? ''
  await nextTick()
  // In the page layout the input is inside v-for, where a template ref
  // would be an array, so it is found by its marker attribute instead.
  const el = (renameInput.value?.querySelector?.('input') as HTMLInputElement | null)
    ?? document.querySelector<HTMLInputElement>('input[data-rename-session]')
  el?.focus()
  el?.select()
}

function cancelRename() {
  renamingID.value = null
}

async function finishRename() {
  const id = renamingID.value
  if (!id) return
  renamingID.value = null
  const title = renameDraft.value.trim()
  const before = sessions.data.value.find(s => s.id === id)
  if (!before || (before.title ?? '') === title) return
  await rename(id, title)
}

async function rename(id: string, title: string): Promise<boolean> {
  loadingSession.value = true
  try {
    const sum = await props.api.sessions.rename(id, title)
    sessions.data.value = sessions.data.value.map(s => (s.id === id ? { ...s, title: sum.title } : s))
    if (current.value?.id === id) current.value = { ...current.value, title: sum.title }
    return true
  } catch (e) {
    emit('error', errorMessage(e))
    return false
  } finally {
    loadingSession.value = false
  }
}

async function select(id: string) {
  if (sending.value || !id) return
  const mine = epoch
  loadingSession.value = true
  try {
    const s = await props.api.sessions.get(id)
    if (mine !== epoch) return
    current.value = s
    live.value = []
    liveUsage.value = null
    emit('session', s.id)
  } catch (e) {
    if (mine === epoch) emit('error', errorMessage(e))
  } finally {
    if (mine === epoch) loadingSession.value = false
  }
}

async function create(title?: string): Promise<AISession | null> {
  const mine = epoch
  loadingSession.value = true
  try {
    const input: AISessionInput = {
      title: (single.value && props.sessionTitle.trim()) || title || undefined,
      credential: newSessionModel.value || undefined,
    }
    if (single.value) input.ref = props.sessionRef
    const s = await props.api.sessions.create(input)
    if (mine !== epoch) return null
    current.value = s
    live.value = []
    liveUsage.value = null
    sessions.run()
    emit('session', s.id)
    return s
  } catch (e) {
    if (mine === epoch) emit('error', errorMessage(e))
    return null
  } finally {
    if (mine === epoch) loadingSession.value = false
  }
}

function toggle(key: string) {
  const set = new Set(expanded.value)
  if (set.has(key)) set.delete(key)
  else set.add(key)
  expanded.value = set
}

function appendDelta(kind: 'assistant' | 'thinking', text: string) {
  const last = live.value.at(-1)
  if (last && last.kind === kind) {
    last.text += text
    return
  }
  live.value.push({ kind, key: `l${++seq}`, text })
}

function onEvent(e: AIEvent) {
  switch (e.type) {
    case 'text':
      appendDelta('assistant', e.text ?? '')
      break
    case 'thinking':
      appendDelta('thinking', e.text ?? '')
      break
    case 'tool_use':
      // A call announced twice is shown and handed on once.
      if (e.call && !announced.has(e.call.id)) {
        announced.add(e.call.id)
        live.value.push({ kind: 'tool', key: `c${e.call.id}`, call: e.call })
        emit('toolCall', e.call)
      }
      break
    case 'tool_result': {
      const r = e.result
      if (!r) break
      const item = live.value.find(i => i.kind === 'tool' && i.call.id === r.id)
      if (item && item.kind === 'tool') item.result = r
      else live.value.push({ kind: 'tool', key: `r${r.id}`, call: { id: r.id, name: r.name, input: null }, result: r })
      break
    }
    case 'usage':
      if (e.usage) {
        const u = liveUsage.value ?? { input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0 }
        u.input_tokens += e.usage.input_tokens
        u.output_tokens += e.usage.output_tokens
        u.cache_read_tokens += e.usage.cache_read_tokens
        u.cache_write_tokens += e.usage.cache_write_tokens
        liveUsage.value = u
      }
      break
    case 'compaction':
      live.value.push({ kind: 'note', key: `l${++seq}`, text: e.text ? `Context compacted: ${e.text}` : 'Earlier context was compacted.' })
      break
    case 'done':
      // A run its caller's budget ended says so in its last text
      // (ai.StopReasonBudget and the other budget_ stop reasons): the
      // note would only repeat it as a code.
      if (e.stop_reason && e.stop_reason !== 'end_turn' && !e.stop_reason.startsWith('budget_')) {
        live.value.push({ kind: 'note', key: `l${++seq}`, text: `Stopped: ${e.stop_reason}` })
      }
      break
    case 'error':
      live.value.push({ kind: 'note', key: `l${++seq}`, text: e.error || 'The run failed.', error: true })
      break
  }
}

async function send() {
  const content = draft.value.trim()
  if (!content || sending.value || !ready.value) return
  const mine = epoch
  let s = current.value
  if (!s) {
    s = await create(content.slice(0, 60))
    if (!s) return
  } else if (!s.title?.trim()) {
    // Before the run starts, since a rename during a run is refused.
    await rename(s.id, content.slice(0, 60))
    if (mine !== epoch) return
  }
  // Read as the message goes, so it is what the host holds now.
  let context = ''
  if (props.context) {
    try {
      context = props.context()
    } catch (e) {
      emit('error', errorMessage(e))
      return
    }
  }
  draft.value = ''
  sending.value = true
  const ctl = new AbortController()
  controller = ctl
  announced = new Set()
  // started is set by the run's first event: a request refused before
  // that (a budget, a busy session) started no run and stored nothing.
  let started = false
  const handle = (e: AIEvent) => {
    started = true
    if (mine === epoch) onEvent(e)
  }
  live.value.push({ kind: 'user', key: `l${++seq}`, text: content })
  try {
    if (context) await props.api.sendMessage(s.id, content, handle, ctl.signal, { context })
    else await props.api.sendMessage(s.id, content, handle, ctl.signal)
  } catch (e) {
    if (mine !== epoch) return
    if ((e as Error)?.name === 'AbortError') {
      live.value.push({ kind: 'note', key: `l${++seq}`, text: 'Stopped.' })
    } else {
      const msg = errorMessage(e)
      live.value.push({ kind: 'note', key: `l${++seq}`, text: msg, error: true })
      emit('error', msg)
      // A question that started no run is in no session: it goes back to
      // the box, unless something else was typed there meanwhile, so it
      // is not lost with the live row.
      if (!started && !draft.value) draft.value = content
    }
  } finally {
    if (controller === ctl) controller = null
  }
  if (mine !== epoch) return
  // The stored session is authoritative for what the model saw and the
  // usage it cost; it replaces the live rows. The component stays busy
  // until it is loaded, so the assistant cannot be switched under a stale
  // reply.
  try {
    const fresh = await props.api.sessions.get(s.id)
    if (mine !== epoch) return
    current.value = fresh
    live.value = live.value.filter(i => i.kind === 'note')
    liveUsage.value = null
  } catch (e) {
    if (mine !== epoch) return
    emit('error', errorMessage(e))
  }
  await sessions.run()
  if (mine !== epoch) return
  sending.value = false
}

function stop() {
  controller?.abort()
}

// A model of another provider kind than the open conversation's, waiting
// for the owner to start a new session on it.
const pendingNewModel = ref<AICredentialRef | null>(null)
const newSessionOpen = ref(false)

async function startOnPendingModel() {
  const m = pendingNewModel.value
  if (!m) return
  chosenModel.value = m.name
  await create()
  pendingNewModel.value = null
}

const pendingDelete = ref<AISessionSummary | null>(null)
const confirmOpen = ref(false)

function askDelete(s: AISessionSummary | null | undefined) {
  if (!s) return
  pendingDelete.value = s
  confirmOpen.value = true
}

async function doDelete() {
  if (!pendingDelete.value) return
  loadingSession.value = true
  try {
    await props.api.sessions.remove(pendingDelete.value.id)
    if (current.value?.id === pendingDelete.value.id) {
      current.value = null
      live.value = []
      liveUsage.value = null
    }
    await sessions.run()
  } finally {
    loadingSession.value = false
  }
}

function inputJSON(call: AIToolCall): string {
  if (call.input === null || call.input === undefined) return ''
  try {
    return JSON.stringify(call.input, null, 2)
  } catch {
    return String(call.input)
  }
}

// The model of the open session, or of the next one.
const modelLabel = computed(() => {
  const s = current.value
  if (s) return s.credential ? `${s.model || s.provider} (${s.credential})` : s.model || s.provider
  const m = models.value.find(x => x.name === newSessionModel.value) ?? status.data.value?.model
  return m ? `${m.model || m.provider} (${m.name})` : ''
})

const currentSummary = computed(() => sessions.data.value.find(s => s.id === current.value?.id) ?? null)
const placeholder = computed(() => {
  if (!ready.value) return 'Configure an AI model credential to start.'
  return props.serviceLabel ? `Message the ${props.serviceLabel} assistant. Enter sends, Shift+Enter adds a line.` : 'Message the assistant. Enter sends, Shift+Enter adds a line.'
})

// The open session's id, '' before one is opened or created.
const sessionId = computed(() => current.value?.id ?? '')

defineExpose({ modelLabel, ready, sessionId })
</script>

<template>
  <div class="flex h-full min-h-0 flex-col" data-slot="assistant-chat" :data-layout="layout">
    <div v-if="unconfigured" class="shrink-0" :class="layout === 'page' ? 'px-6 pb-4' : 'px-4 pb-3'">
      <AppNotice inline>
        <slot name="unconfigured">
          No AI model credential is configured for your account. Add a model credential on the Credentials page, or ask an administrator to add one for the whole account.
        </slot>
      </AppNotice>
    </div>
    <div v-else-if="status.error.value" class="shrink-0" :class="layout === 'page' ? 'px-6 pb-4' : 'px-4 pb-3'">
      <AppNotice inline tone="bad">{{ status.error.value }}</AppNotice>
    </div>

    <!-- Panel layout: the sessions are a dropdown above the transcript. -->
    <div v-if="layout === 'panel' && !single" class="flex shrink-0 items-center gap-1 border-b px-3 py-2" data-slot="assistant-sessions-bar">
      <div v-if="renamingID && current && renamingID === current.id" ref="renameInput" class="min-w-0 flex-1">
        <Input
          v-model="renameDraft" data-rename-session class="h-7 text-sm" aria-label="Session title" placeholder="Session title"
          maxlength="200"
          @keydown.enter.prevent="finishRename" @keydown.escape.prevent="cancelRename" @blur="finishRename"
        />
      </div>
      <Select v-else :model-value="current?.id ?? ''" :disabled="busy" @update:model-value="v => select(String(v))">
        <SelectTrigger size="sm" class="min-w-0 flex-1" aria-label="Session">
          <!-- The trigger names the session alone: reka-ui's own value is
               the item's text, its time run into its title. -->
          <SelectValue :placeholder="sessions.data.value.length ? 'Choose a session' : 'New conversation'">
            <span v-if="current" class="truncate">{{ titleOf(currentSummary ?? current) }}</span>
          </SelectValue>
        </SelectTrigger>
        <SelectContent>
          <SelectItem v-for="s in sessions.data.value" :key="s.id" :value="s.id" class="*:[span]:last:min-w-0 *:[span]:last:flex-1">
            <span class="truncate">{{ titleOf(s) }}</span>
            <span class="ml-auto shrink-0 pl-3 text-xs text-muted-foreground">{{ fmtRelative(s.updated_at) }}</span>
          </SelectItem>
        </SelectContent>
      </Select>
      <Button v-if="current" variant="ghost" size="icon-sm" aria-label="Rename session" :disabled="sending" @click="startRename(current)"><PencilIcon /></Button>
      <Button v-if="current" variant="ghost" size="icon-sm" aria-label="Delete session" :disabled="sending" @click="askDelete(currentSummary)"><Trash2Icon /></Button>
      <Button size="sm" variant="outline" :disabled="!ready || busy" aria-label="New session" @click="create()"><PlusIcon /> New</Button>
    </div>

    <div class="flex min-h-0 flex-1" :class="layout === 'page' && 'border-t'">
      <!-- Page layout: the sessions are a sidebar. -->
      <aside v-if="layout === 'page' && !single" class="flex w-64 shrink-0 flex-col border-r" data-slot="assistant-sessions">
        <div class="flex items-center gap-1 border-b px-2 py-2">
          <span class="flex-1 px-1 text-xs text-muted-foreground">Sessions <span v-if="sessions.loading.value">(loading)</span></span>
          <Button size="sm" :disabled="!ready || busy" @click="create()"><PlusIcon /> New session</Button>
        </div>
        <div class="min-h-0 flex-1 overflow-auto">
          <p v-if="sessions.error.value" class="px-3 py-2 text-xs text-destructive">{{ sessions.error.value }}</p>
          <p v-else-if="!sessions.loading.value && sessions.data.value.length === 0" class="px-3 py-2 text-xs text-muted-foreground">No sessions yet.</p>
          <ul v-else>
            <li
              v-for="s in sessions.data.value"
              :key="s.id"
              class="group flex items-start gap-1 border-b px-3 py-2 text-sm hover:bg-accent"
              :class="current?.id === s.id ? 'bg-accent' : ''"
            >
              <div v-if="renamingID === s.id" class="min-w-0 flex-1 py-0.5">
                <Input
                  v-model="renameDraft" data-rename-session class="h-7 text-sm" aria-label="Session title" placeholder="Session title"
                  maxlength="200"
                  @keydown.enter.prevent="finishRename" @keydown.escape.prevent="cancelRename" @blur="finishRename"
                />
              </div>
              <button v-else type="button" class="min-w-0 flex-1 text-left" :disabled="sending" @click="select(s.id)" @dblclick="startRename(s)">
                <div class="truncate" :title="titleOf(s)">{{ titleOf(s) }}</div>
                <div class="truncate text-xs text-muted-foreground" :title="s.model || s.provider">{{ s.model || s.provider }}</div>
                <div class="text-xs text-muted-foreground">{{ fmtRelative(s.updated_at) }} <span v-if="s.message_count">&middot; {{ fmtInt(s.message_count) }} msgs</span></div>
              </button>
              <Button
                v-if="renamingID !== s.id"
                variant="ghost" size="icon-sm" class="opacity-0 group-hover:opacity-100" aria-label="Rename session"
                :disabled="sending" @click="startRename(s)"
              ><PencilIcon /></Button>
              <Button
                v-if="renamingID !== s.id"
                variant="ghost" size="icon-sm" class="opacity-0 group-hover:opacity-100" aria-label="Delete session"
                :disabled="sending" @click="askDelete(s)"
              ><Trash2Icon /></Button>
            </li>
          </ul>
        </div>
      </aside>

      <section class="flex min-w-0 flex-1 flex-col">
        <div ref="transcript" class="min-h-0 flex-1 overflow-auto" :class="layout === 'page' ? 'px-6 py-4' : 'px-3 py-3'" data-slot="assistant-transcript">
          <p v-if="loadingSession" class="text-sm text-muted-foreground">Loading session...</p>
          <p v-else-if="items.length === 0" class="text-sm text-muted-foreground">
            {{ current ? 'No messages yet.' : 'Start a conversation below.' }}
          </p>
          <div v-else class="mx-auto flex max-w-3xl flex-col gap-3">
            <template v-for="it in items" :key="it.key">
              <div v-if="it.kind === 'user'" class="flex justify-end">
                <div class="max-w-[85%] whitespace-pre-wrap rounded-lg bg-primary px-3 py-2 text-sm text-primary-foreground">{{ it.text }}</div>
              </div>
              <div v-else-if="it.kind === 'assistant'" class="flex justify-start">
                <div class="max-w-[85%] rounded-lg border bg-card px-3 py-2 text-sm" :class="isWide(it.text) ? 'w-full' : ''">
                  <AssistantMarkdown :text="it.text" :streaming="isStreaming(it)" charts :blocks="blocks" @link="(href, event) => emit('link', href, event)" />
                </div>
              </div>
              <div v-else-if="it.kind === 'thinking'" class="text-xs text-muted-foreground">
                <button type="button" class="flex items-center gap-1" @click="toggle(it.key)">
                  <component :is="expanded.has(it.key) ? ChevronDownIcon : ChevronRightIcon" class="size-3" />
                  <span class="italic">Thinking</span>
                </button>
                <div v-if="expanded.has(it.key)" class="mt-1 whitespace-pre-wrap border-l pl-3 italic">{{ it.text }}</div>
              </div>
              <div v-else-if="it.kind === 'tool'" class="rounded-md border text-xs">
                <button type="button" class="flex w-full items-center gap-2 px-3 py-1.5 text-left hover:bg-accent" @click="toggle(it.key)">
                  <component :is="expanded.has(it.key) ? ChevronDownIcon : ChevronRightIcon" class="size-3 shrink-0" />
                  <WrenchIcon class="size-3 shrink-0 text-muted-foreground" />
                  <span class="truncate font-mono">Called {{ it.call.name }}</span>
                  <span v-if="!it.result" class="ml-auto shrink-0 text-muted-foreground">running</span>
                  <span v-else-if="it.result.denied" class="ml-auto shrink-0 text-destructive">denied</span>
                  <span v-else-if="it.result.result?.is_error" class="ml-auto shrink-0 text-destructive">error</span>
                </button>
                <div v-if="expanded.has(it.key)" class="grid gap-2 border-t px-3 py-2">
                  <div v-if="inputJSON(it.call)">
                    <div class="mb-1 text-muted-foreground">Input</div>
                    <pre class="max-h-64 overflow-auto whitespace-pre-wrap font-mono">{{ inputJSON(it.call) }}</pre>
                  </div>
                  <div v-if="it.result">
                    <div class="mb-1 text-muted-foreground">{{ it.result.denied ? 'Denied' : 'Result' }}</div>
                    <pre class="max-h-64 overflow-auto whitespace-pre-wrap font-mono" :class="it.result.denied || it.result.result?.is_error ? 'text-destructive' : ''">{{ it.result.result?.content }}</pre>
                  </div>
                </div>
              </div>
              <div v-else class="text-center text-xs" :class="it.error ? 'text-destructive' : 'text-muted-foreground'">{{ it.text }}</div>
            </template>
            <div v-if="sending && live.at(-1)?.kind !== 'assistant'" class="text-xs text-muted-foreground">Working...</div>
          </div>
        </div>

        <div class="shrink-0 border-t" :class="layout === 'page' ? 'px-6 py-3' : 'px-3 py-2'" data-slot="assistant-composer">
          <div class="mx-auto flex max-w-3xl flex-col gap-2">
            <div class="flex items-end gap-2">
              <Textarea
                v-model="draft"
                class="min-h-10 max-h-48 flex-1"
                :placeholder="placeholder"
                :disabled="!ready"
                @keydown.enter.exact.prevent="send"
              />
              <Button v-if="sending" variant="outline" size="sm" @click="stop"><SquareIcon /> Stop</Button>
              <Button v-else size="sm" :disabled="!ready || !draft.trim()" @click="send"><SendIcon /> Send</Button>
            </div>
            <div class="flex flex-wrap items-center gap-x-3 text-xs tabular-nums text-muted-foreground">
              <span>{{ fmtInt(usage.input_tokens) }} in</span>
              <span>{{ fmtInt(usage.output_tokens) }} out</span>
              <span>{{ fmtInt(usage.cache_read_tokens) }} cache read</span>
              <span>{{ fmtInt(usage.cache_write_tokens) }} cache write</span>
              <Select
                v-if="models.length > 1"
                :model-value="pickerValue"
                :disabled="sending || switching || loadingSession"
                @update:model-value="v => chooseModel(String(v))"
              >
                <SelectTrigger
                  size="sm" class="ml-auto min-w-0 max-w-64 text-xs" data-slot="assistant-model"
                  aria-label="Model" :title="current ? 'Model for this conversation' : 'Model for a new conversation'"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem v-if="unlistedModel" :value="UNLISTED_MODEL" disabled>{{ modelOptionLabel(unlistedModel) }}</SelectItem>
                  <SelectGroup v-for="g in groupedModels" :key="g.label">
                    <SelectLabel v-if="g.label">{{ g.label }}</SelectLabel>
                    <SelectItem v-for="m in g.models" :key="m.name" :value="m.name">{{ modelOptionLabel(m) }}</SelectItem>
                  </SelectGroup>
                </SelectContent>
              </Select>
              <span v-else-if="modelLabel" class="ml-auto truncate" :title="modelLabel">{{ modelLabel }}</span>
            </div>
          </div>
        </div>
      </section>
    </div>

    <ConfirmDialog
      v-model:open="newSessionOpen"
      title="Start a new session?"
      :description="`${pendingNewModel ? modelOptionLabel(pendingNewModel) : 'This model'} uses another API than this conversation's model, so it cannot continue this conversation. A new session starts on it; this one stays in the list.`"
      confirm-text="New session"
      :action="startOnPendingModel"
      @error="m => emit('error', m)"
    />
    <ConfirmDialog
      v-model:open="confirmOpen"
      title="Delete session?"
      :description="`${pendingDelete ? titleOf(pendingDelete) : ''} and its messages will be removed.`"
      confirm-text="Delete"
      destructive
      :action="doDelete"
      @error="m => emit('error', m)"
    />
  </div>
</template>
