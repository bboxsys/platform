<script setup lang="ts">
import { ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { invitationsApi, oauthApi } from '@/api/admin'
import { heldInviteToken, inviteTokenIn, withoutInviteToken } from '@/lib/invitation'
import { beginSignIn, errorMessage, newSignInNonce, signInReturnTo, ssoLabel } from '@bboxsys/ui'
import { useSessionStore } from '@/stores/session'
import type { PublicInvitation } from '@bboxsys/ui'
import { fmtRelative } from '@bboxsys/ui'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Badge } from '@/components/ui/badge'
import { Separator } from '@/components/ui/separator'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Alert, AlertDescription } from '@/components/ui/alert'

const route = useRoute()
const router = useRouter()
const session = useSessionStore()

const token = ref('')
const invitation = ref<PublicInvitation | null>(null)
const error = ref('')
const busy = ref(false)
const oauthEnabled = ref(false)
// The slug of the invited account's OIDC connection, '' when it has none,
// and the label of its button, which names the account and provider.
const oidcSlug = ref('')
const oidcButton = ref('')
const form = ref({ firstname: '', lastname: '', password: '', confirm: '' })

// The token leaves the address bar before anything else is asked. It stays in
// the history entry's state, which a reload and the way back from an identity
// provider keep. A second link opened in this tab changes the address alone
// and is another invitation.
watch(() => [route.hash, route.query.token], async () => {
  const linked = inviteTokenIn(route)
  if (!linked && token.value) return // the replace below
  token.value = linked || heldInviteToken()
  if (linked) await router.replace(withoutInviteToken(route, linked))
  await load()
}, { immediate: true })

async function load() {
  invitation.value = null
  error.value = ''
  oidcSlug.value = ''
  if (!token.value) {
    error.value = 'This link is missing its invitation token.'
    return
  }
  try {
    invitation.value = await invitationsApi.lookup(token.value)
    if (invitation.value.status !== 'pending') error.value = `This invitation is ${invitation.value.status}.`
  } catch (e) {
    error.value = errorMessage(e)
  }
  try {
    oauthEnabled.value = !!(await oauthApi.config()).enabled
  } catch {
    oauthEnabled.value = false
  }
  if (invitation.value?.account_id) {
    try {
      const cfg = await oauthApi.oidcConfig(invitation.value.account_id)
      oidcSlug.value = cfg.enabled && cfg.slug ? cfg.slug : ''
      oidcButton.value = ssoLabel(cfg)
    } catch {
      oidcSlug.value = ''
    }
  }
}

async function accept() {
  if (form.value.password !== form.value.confirm) {
    error.value = 'Passwords do not match.'
    return
  }
  busy.value = true
  error.value = ''
  try {
    const res = await invitationsApi.redeem(token.value, {
      firstname: form.value.firstname,
      lastname: form.value.lastname,
      password: form.value.password,
    })
    session.adopt(res)
    router.replace('/')
  } catch (e) {
    error.value = errorMessage(e)
  } finally {
    busy.value = false
  }
}

// Both buttons send the invitation token in a POST body and navigate to the
// provider's address the admin answers. Google comes back to the OAuth
// callback page with code and state; an OIDC connection to return_to, the
// same page, with the session in the fragment and the nonce that binds it
// to this tab in the query.
async function google() {
  error.value = ''
  try {
    window.location.href = beginSignIn(await oauthApi.google({ invite_token: token.value }))
  } catch (e) {
    error.value = errorMessage(e)
  }
}

async function oidc() {
  error.value = ''
  try {
    const nonce = newSignInNonce()
    const res = await oauthApi.oidc(oidcSlug.value, { invite_token: token.value, return_to: signInReturnTo('/oauth/callback', nonce) })
    window.location.href = beginSignIn(res, nonce)
  } catch (e) {
    error.value = errorMessage(e)
  }
}
</script>

<template>
  <div class="flex min-h-svh items-center justify-center bg-muted/40 p-4">
    <Card class="w-full max-w-sm">
      <CardHeader>
        <CardTitle>You're invited</CardTitle>
        <CardDescription v-if="invitation">
          <span v-if="invitation.invited_by_name">{{ invitation.invited_by_name }} invited you</span><span v-else>You were invited</span>
          to join <strong>{{ invitation.account_name || 'an account' }}</strong> as
          <Badge v-for="r in invitation.roles" :key="r" variant="outline" class="ml-1 capitalize">{{ r }}</Badge>.
          Expires {{ fmtRelative(invitation.expires_at) }}.
        </CardDescription>
      </CardHeader>
      <CardContent class="grid gap-4">
        <Alert v-if="error" variant="destructive"><AlertDescription>{{ error }}</AlertDescription></Alert>

        <form v-if="invitation && invitation.status === 'pending'" class="grid gap-3" @submit.prevent="accept">
          <div class="grid gap-1.5">
            <Label>Email</Label>
            <Input :model-value="invitation.email" readonly />
          </div>
          <div class="grid grid-cols-2 gap-3">
            <div class="grid gap-1.5">
              <Label for="first">First name</Label>
              <Input id="first" v-model="form.firstname" autofocus />
            </div>
            <div class="grid gap-1.5">
              <Label for="last">Last name</Label>
              <Input id="last" v-model="form.lastname" />
            </div>
          </div>
          <div class="grid gap-1.5">
            <Label for="pw">Password</Label>
            <Input id="pw" v-model="form.password" type="password" minlength="8" required autocomplete="new-password" />
          </div>
          <div class="grid gap-1.5">
            <Label for="pw2">Confirm password</Label>
            <Input id="pw2" v-model="form.confirm" type="password" minlength="8" required autocomplete="new-password" />
          </div>
          <Button type="submit" :disabled="busy">{{ busy ? 'Creating your account' : 'Accept invitation' }}</Button>
          <template v-if="oauthEnabled || oidcSlug">
            <div class="my-1 flex items-center gap-3 text-xs text-muted-foreground"><Separator class="flex-1" /> or <Separator class="flex-1" /></div>
            <Button v-if="oauthEnabled" type="button" variant="outline" @click="google">Continue with Google</Button>
            <Button v-if="oidcSlug" type="button" variant="outline" @click="oidc">{{ oidcButton }}</Button>
          </template>
        </form>

        <Button v-else-if="error" variant="outline" @click="router.replace('/login')">Go to sign in</Button>
      </CardContent>
    </Card>
  </div>
</template>
