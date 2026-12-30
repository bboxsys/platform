<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { KeyRoundIcon } from '@lucide/vue'
import { HttpError } from '../lib/http'
import { SSO_BUTTON_LABEL, SSO_CALLBACK_PATH, oidcConfig, rememberSSO, rememberedSSO, ssoLabel, startSSO } from '../lib/signin'
import type { SessionStore } from '../session/createSessionStore'
import MovedServiceNotice from './MovedServiceNotice.vue'
import { Button } from '../ui/button'
import { Input } from '../ui/input'
import { Label } from '../ui/label'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '../ui/card'
import { Alert, AlertDescription } from '../ui/alert'
import { Separator } from '../ui/separator'

// LoginCard is the sign-in form shared by every bboxsys SPA. It owns the
// email/password fields, the error mapping, and the login service footer;
// the app owns the store, the branding, and what happens after success.
const props = withDefaults(defineProps<{
  session: SessionStore
  title: string
  description?: string
  // Image URL for the mark above the title. Use the "logo" slot instead for
  // an icon component.
  logo?: string
  logoAlt?: string
  // Shows a "Continue with ..." button that emits "oauth" when clicked.
  oauthEnabled?: boolean
  oauthLabel?: string
  // Offers single sign-on through an account's OIDC connection: the one the
  // page's address names (?sso={slug}), else the one this browser last
  // signed in through. The sign-in returns to ssoCallbackPath, where the app
  // mounts SignInCallback.
  sso?: boolean
  ssoCallbackPath?: string
}>(), {
  description: '',
  logo: '',
  logoAlt: '',
  oauthEnabled: false,
  oauthLabel: 'Continue with Google',
  sso: false,
  ssoCallbackPath: SSO_CALLBACK_PATH,
})

const emit = defineEmits<{
  success: []
  oauth: []
}>()

const email = ref('')
const password = ref('')
const error = ref('')
const busy = ref(false)

// The connection the single sign-on button starts, and the button's
// tooltip, which names its account and provider so the page says whose
// sign-in it starts.
const ssoSlug = ref('')
const ssoTitle = ref('')

onMounted(async () => {
  await props.session.bootstrapEndpoints()
  if (!props.sso) return
  const named = new URLSearchParams(window.location.search).get('sso')?.trim() ?? ''
  const slug = named || rememberedSSO()
  if (!slug) return
  try {
    const cfg = await oidcConfig(props.session.loginBase(), slug)
    if (cfg.enabled && cfg.slug) {
      ssoSlug.value = cfg.slug
      ssoTitle.value = ssoLabel(cfg)
      return
    }
  } catch {
    // No answer: no button.
  }
  // A remembered connection that is gone is forgotten.
  if (!named) rememberSSO('')
})

async function singleSignOn() {
  error.value = ''
  try {
    const url = await startSSO(props.session.loginBase(), ssoSlug.value, props.ssoCallbackPath)
    rememberSSO(ssoSlug.value)
    window.location.assign(url)
  } catch (e) {
    error.value = signInError(e)
  }
}

// waitText says how long Retry-After asks to wait: seconds under a minute,
// whole minutes (rounded up) from there.
function waitText(seconds: number): string {
  if (seconds < 60) return seconds <= 1 ? '1 second' : `${seconds} seconds`
  const m = Math.ceil(seconds / 60)
  return m === 1 ? '1 minute' : `${m} minutes`
}

// signInError says what a refused sign-in means. A 429 is the server's
// limit on sign-in attempts from this address, a 403 a locked account;
// both say when to try again when the answer has a Retry-After.
function signInError(e: unknown): string {
  if (!(e instanceof HttpError)) return (e as Error).message
  const wait = e.retryAfter
  switch (e.status) {
    case 401:
      return 'Email or password is incorrect.'
    case 429:
      return wait !== undefined
        ? `Too many sign-in attempts. Try again in ${waitText(wait)}.`
        : 'Too many sign-in attempts. Try again later.'
    case 403:
      return wait !== undefined
        ? `This account is locked after too many failed sign-ins. Try again in ${waitText(wait)}.`
        : 'This account is locked. Ask an administrator to unlock it.'
    default:
      return e.message
  }
}

async function submit() {
  error.value = ''
  busy.value = true
  try {
    await props.session.login(email.value.trim(), password.value)
    emit('success')
  } catch (e) {
    error.value = signInError(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="flex min-h-svh items-center justify-center bg-muted/40 p-4">
    <Card class="w-full max-w-sm">
      <CardHeader class="text-center">
        <slot name="logo">
          <img v-if="logo" :src="logo" :alt="logoAlt || title" class="mx-auto mb-2 size-12 rounded-lg" />
        </slot>
        <CardTitle>{{ title }}</CardTitle>
        <CardDescription v-if="description">{{ description }}</CardDescription>
      </CardHeader>
      <CardContent>
        <form class="grid gap-4" @submit.prevent="submit">
          <MovedServiceNotice :session="session" inline />
          <div class="grid gap-1.5">
            <Label for="email">Email</Label>
            <Input id="email" v-model="email" type="email" autocomplete="username" required autofocus />
          </div>
          <div class="grid gap-1.5">
            <Label for="password">Password</Label>
            <Input id="password" v-model="password" type="password" autocomplete="current-password" required />
          </div>
          <Alert v-if="error" variant="destructive" data-slot="login-error">
            <AlertDescription>{{ error }}</AlertDescription>
          </Alert>
          <Button type="submit" class="w-full" :disabled="busy">{{ busy ? 'Signing in' : 'Sign in' }}</Button>
        </form>
        <template v-if="oauthEnabled">
          <div class="my-4 flex items-center gap-3 text-xs text-muted-foreground">
            <Separator class="flex-1" /> or <Separator class="flex-1" />
          </div>
          <Button variant="outline" class="w-full" @click="emit('oauth')">{{ oauthLabel }}</Button>
        </template>
        <Button
          v-if="ssoSlug"
          type="button"
          variant="outline"
          class="mt-4 w-full"
          :title="ssoTitle"
          data-slot="login-sso"
          @click="singleSignOn"
        >
          <KeyRoundIcon />
          {{ SSO_BUTTON_LABEL }}
        </Button>
        <slot />
        <p
          v-if="session.endpoint('login_service')"
          class="mt-4 truncate text-center text-xs text-muted-foreground"
          data-slot="login-service"
        >
          {{ session.endpoint('login_service') }}
        </p>
      </CardContent>
    </Card>
  </div>
</template>
