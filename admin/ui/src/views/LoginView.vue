<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { KeyRoundIcon } from '@lucide/vue'
import { LoginCard, SSO_BUTTON_LABEL, beginSignIn, errorMessage, newSignInNonce, signInReturnTo, ssoLabel } from '@bboxsys/ui'
import { useSessionStore } from '@/stores/session'
import { oauthApi } from '@/api/admin'
import { useBrandingStore } from '@/stores/branding'
import { Button } from '@/components/ui/button'
import logo from '@/assets/logo.svg'

const session = useSessionStore()
const brand = useBrandingStore()
const route = useRoute()
const router = useRouter()

const error = ref('')
const oauthEnabled = ref(false)
// The account's OIDC connection, from the login link the identity
// provider tab gives (/login?sso={slug}), when it is enabled, and the
// tooltip of its button, which names its account and provider.
const ssoSlug = ref('')
const ssoButton = ref('')

onMounted(async () => {
  brand.load()
  const sso = typeof route.query.sso === 'string' ? route.query.sso.trim() : ''
  await Promise.all([
    oauthApi.config().then(
      cfg => { oauthEnabled.value = !!cfg.enabled },
      () => { oauthEnabled.value = false },
    ),
    sso
      ? oauthApi.oidcConfigBySlug(sso).then(
          cfg => {
            ssoSlug.value = cfg.enabled && cfg.slug ? cfg.slug : ''
            ssoButton.value = ssoLabel(cfg)
          },
          () => { ssoSlug.value = '' },
        )
      : Promise.resolve(),
  ])
})

function done() {
  const redirect = typeof route.query.redirect === 'string' ? route.query.redirect : '/'
  router.replace(redirect)
}

async function google() {
  error.value = ''
  try {
    window.location.href = beginSignIn(await oauthApi.google())
  } catch (e) {
    error.value = (e as Error).message
  }
}

// An OIDC connection comes back to the callback page with the session in
// the fragment and the nonce that binds it to this tab in the query.
async function sso() {
  error.value = ''
  try {
    const nonce = newSignInNonce()
    const res = await oauthApi.oidc(ssoSlug.value, { return_to: signInReturnTo('/oauth/callback', nonce) })
    window.location.href = beginSignIn(res, nonce)
  } catch (e) {
    error.value = errorMessage(e)
  }
}
</script>

<template>
  <LoginCard
    :session="session"
    :title="`${brand.name} Admin`"
    description="Sign in to manage accounts and users"
    :oauth-enabled="oauthEnabled"
    @success="done"
    @oauth="google"
  >
    <template #logo>
      <img v-if="brand.logoUrl" :src="brand.logoUrl" :alt="brand.name" class="mx-auto mb-2 size-12 rounded-lg" />
      <img v-else-if="brand.isDefault" :src="logo" alt="Black Box" class="mx-auto mb-2 size-12" />
      <div v-else class="mx-auto mb-2 flex size-12 items-center justify-center rounded-lg bg-primary text-lg font-bold text-primary-foreground">{{ brand.monogram }}</div>
    </template>
    <!-- A short label that fits; the tooltip says whose sign-in it starts. -->
    <Button v-if="ssoSlug" type="button" variant="outline" class="mt-4 w-full" :title="ssoButton" @click="sso">
      <KeyRoundIcon />
      {{ SSO_BUTTON_LABEL }}
    </Button>
    <p v-if="error" class="mt-4 text-center text-xs text-destructive">{{ error }}</p>
  </LoginCard>
</template>
