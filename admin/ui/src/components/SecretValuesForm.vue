<script lang="ts">
import { SECRET_KEY_PATTERN, SECRET_MAX_KEYS, SECRET_MAX_VALUE_BYTES } from '@bboxsys/ui'

// One named value of a secret version as the form holds it.
export interface ValueRow {
  key: string
  value: string
}

export function emptyRows(keys: string[] = []): ValueRow[] {
  return keys.length ? keys.map(key => ({ key, value: '' })) : [{ key: '', value: '' }]
}

// valuesProblem says what keeps the rows from being a version, or '' when
// they are one: one to SECRET_MAX_KEYS keys, each a valid and distinct
// name, each value at most SECRET_MAX_VALUE_BYTES.
export function valuesProblem(rows: ValueRow[]): string {
  const used = rows.filter(r => r.key.trim() || r.value)
  if (!used.length) return 'A version holds at least one value.'
  if (used.length > SECRET_MAX_KEYS) return `A version holds at most ${SECRET_MAX_KEYS} values.`
  const seen = new Set<string>()
  const enc = new TextEncoder()
  for (const r of used) {
    const key = r.key.trim()
    if (!SECRET_KEY_PATTERN.test(key)) {
      return `"${key || '(empty)'}" is not a key: lower-case letters, digits, '.', '_' and '-', starting with a letter or digit, at most 63.`
    }
    if (seen.has(key)) return `The key ${key} is there twice.`
    seen.add(key)
    if (enc.encode(r.value).length > SECRET_MAX_VALUE_BYTES) return `The value of ${key} is over 64 KiB.`
  }
  return ''
}

export function valuesOf(rows: ValueRow[]): Record<string, string> {
  const out: Record<string, string> = {}
  for (const r of rows) {
    if (r.key.trim() || r.value) out[r.key.trim()] = r.value
  }
  return out
}
</script>

<script setup lang="ts">
import { ref } from 'vue'
import { toast } from 'vue-sonner'
import { FileUpIcon, PlusIcon, XIcon } from '@lucide/vue'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'

// The values of one secret version, written and never read back: the
// rows start empty and nothing here is ever filled from the server.
const rows = defineModel<ValueRow[]>({ required: true })

const fileInput = ref<HTMLInputElement | null>(null)
let fileRow = -1

function add() {
  if (rows.value.length >= SECRET_MAX_KEYS) return
  rows.value = [...rows.value, { key: '', value: '' }]
}

function remove(i: number) {
  const next = rows.value.filter((_, j) => j !== i)
  rows.value = next.length ? next : [{ key: '', value: '' }]
}

function setKey(i: number, v: string | number) {
  rows.value = rows.value.map((r, j) => (j === i ? { ...r, key: String(v) } : r))
}

function setValue(i: number, v: string | number) {
  rows.value = rows.value.map((r, j) => (j === i ? { ...r, value: String(v) } : r))
}

function pickFile(i: number) {
  fileRow = i
  fileInput.value?.click()
}

// Reads a file (a certificate, a key) into a row's value, and names the
// row after the file when it has no key yet.
async function loadFile(e: Event) {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file || fileRow < 0) return
  if (file.size > SECRET_MAX_VALUE_BYTES) {
    toast.error(`${file.name} is over 64 KiB.`)
    return
  }
  const text = await file.text()
  const i = fileRow
  rows.value = rows.value.map((r, j) => {
    if (j !== i) return r
    const key = r.key || file.name.toLowerCase().replace(/[^a-z0-9_.-]/g, '-').replace(/^[^a-z0-9]+/, '').slice(0, 63)
    return { key, value: text }
  })
}
</script>

<template>
  <div class="grid gap-3">
    <div v-for="(row, i) in rows" :key="i" class="grid gap-1.5 rounded-md border p-2">
      <div class="flex items-center gap-2">
        <Label :for="`skey-${i}`" class="sr-only">Key</Label>
        <Input
          :id="`skey-${i}`"
          :model-value="row.key"
          placeholder="key"
          class="h-8 font-mono text-xs"
          autocomplete="off"
          spellcheck="false"
          @update:model-value="v => setKey(i, v)"
        />
        <Button type="button" variant="ghost" size="icon-sm" title="Load the value from a file" aria-label="Load from file" @click="pickFile(i)"><FileUpIcon /></Button>
        <Button type="button" variant="ghost" size="icon-sm" title="Remove this value" aria-label="Remove" @click="remove(i)"><XIcon /></Button>
      </div>
      <Label :for="`sval-${i}`" class="sr-only">Value</Label>
      <Textarea
        :id="`sval-${i}`"
        :model-value="row.value"
        placeholder="value"
        class="max-h-40 min-h-9 font-mono text-xs"
        autocomplete="off"
        spellcheck="false"
        @update:model-value="v => setValue(i, v)"
      />
    </div>
    <div>
      <Button type="button" variant="outline" size="sm" :disabled="rows.length >= SECRET_MAX_KEYS" :title="`At most ${SECRET_MAX_KEYS} values`" @click="add">
        <PlusIcon /> Add value
      </Button>
    </div>
    <input ref="fileInput" type="file" class="hidden" @change="loadFile" />
  </div>
</template>
