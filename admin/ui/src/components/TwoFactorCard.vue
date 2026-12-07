<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { toast } from 'vue-sonner'
import { CopyIcon } from '@lucide/vue'
import { meApi, type TOTPEnrolment, type TOTPState } from '@/api/admin'
import { errorMessage, fmtDateTime } from '@bboxsys/ui'
import ToneLabel from '@/components/ToneLabel.vue'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'

// The caller's two-factor (TOTP) enrolment, platform docs/TELEGRAM.md
// section 3. The secret and the QR image live in this component's state
// while a set-up is open, and nowhere else.

const state = ref<TOTPState | null>(null)
const loadError = ref('')
const enrolment = ref<TOTPEnrolment | null>(null)
const removing = ref(false)
const code = ref('')
const busy = ref(false)

async function load() {
  try {
    state.value = await meApi.totp()
    loadError.value = ''
  } catch (e) {
    loadError.value = errorMessage(e)
  }
}
onMounted(load)

const qrSrc = computed(() => (enrolment.value ? `data:image/png;base64,${enrolment.value.qr_png}` : ''))

function reset() {
  enrolment.value = null
  removing.value = false
  code.value = ''
}

async function startSetup() {
  busy.value = true
  try {
    enrolment.value = await meApi.startTOTP()
    code.value = ''
  } catch (e) {
    toast.error(errorMessage(e))
  } finally {
    busy.value = false
  }
}

async function confirmSetup() {
  busy.value = true
  try {
    await meApi.confirmTOTP(code.value)
    toast.success('Two-factor is on')
    reset()
    await load()
  } catch (e) {
    toast.error(errorMessage(e))
    code.value = ''
  } finally {
    busy.value = false
  }
}

async function confirmRemove() {
  busy.value = true
  try {
    await meApi.removeTOTP(code.value)
    toast.success('Two-factor is off')
    reset()
    await load()
  } catch (e) {
    toast.error(errorMessage(e))
    code.value = ''
  } finally {
    busy.value = false
  }
}

async function copySecret() {
  if (!enrolment.value) return
  try {
    await navigator.clipboard.writeText(enrolment.value.secret)
    toast.success('Copied the secret')
  } catch {
    toast.error('Could not copy. Select the secret and copy it.')
  }
}

function startRemove() {
  removing.value = true
  code.value = ''
}
</script>

<template>
  <Card>
    <CardHeader>
      <CardTitle class="text-base">Two-factor</CardTitle>
    </CardHeader>
    <CardContent class="grid gap-4 text-sm">
      <p v-if="loadError" class="text-destructive">{{ loadError }}</p>
      <template v-else-if="state">
        <div class="flex items-center justify-between gap-4">
          <div class="grid gap-1">
            <ToneLabel :tone="state.enrolled ? 'good' : 'muted'" :label="state.enrolled ? 'On' : 'Off'" />
            <span v-if="state.enrolled && state.enrolled_at" class="text-xs text-muted-foreground">
              Since {{ fmtDateTime(state.enrolled_at) }}
            </span>
          </div>
          <Button v-if="!state.enrolled && !enrolment" size="sm" :disabled="busy" @click="startSetup">Set up</Button>
          <Button v-if="state.enrolled && !removing" size="sm" variant="outline" @click="startRemove">Remove</Button>
        </div>

        <form v-if="enrolment" class="grid gap-3" @submit.prevent="confirmSetup">
          <p class="text-muted-foreground">
            Scan the code with an authenticator app, or enter the secret by hand, then type the six-digit code it shows.
          </p>
          <img :src="qrSrc" alt="QR code for an authenticator app" class="size-48 self-center justify-self-center rounded-md bg-white p-1">
          <div class="grid gap-1.5">
            <Label for="totp-secret">Secret</Label>
            <div class="flex gap-2">
              <Input id="totp-secret" :model-value="enrolment.secret" readonly class="font-mono text-xs" />
              <Button type="button" variant="outline" size="icon" aria-label="Copy the secret" @click="copySecret"><CopyIcon /></Button>
            </div>
            <span class="text-xs text-muted-foreground">Shown once. The set-up ends {{ fmtDateTime(enrolment.expires_at) }}.</span>
          </div>
          <div class="grid gap-1.5">
            <Label for="totp-first">Code</Label>
            <Input id="totp-first" v-model="code" inputmode="numeric" autocomplete="one-time-code" maxlength="7" required class="w-40 font-mono" />
          </div>
          <div class="flex justify-end gap-2">
            <Button type="button" variant="ghost" :disabled="busy" @click="reset">Cancel</Button>
            <Button type="submit" :disabled="busy || !code">Turn on</Button>
          </div>
        </form>

        <form v-if="removing" class="grid gap-3" @submit.prevent="confirmRemove">
          <div class="grid gap-1.5">
            <Label for="totp-remove">Code from your authenticator app</Label>
            <Input id="totp-remove" v-model="code" inputmode="numeric" autocomplete="one-time-code" maxlength="7" required class="w-40 font-mono" />
          </div>
          <div class="flex justify-end gap-2">
            <Button type="button" variant="ghost" :disabled="busy" @click="reset">Cancel</Button>
            <Button type="submit" variant="destructive" :disabled="busy || !code">Remove two-factor</Button>
          </div>
        </form>
      </template>
    </CardContent>
  </Card>
</template>
