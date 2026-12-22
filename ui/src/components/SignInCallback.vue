<script setup lang="ts">
import { onMounted, ref } from 'vue'
import type { SessionStore } from '../session/createSessionStore'
import { endSignIn, takeSignInFragment } from '../lib/signin'
import { Button } from '../ui/button'

// SignInCallback is the page a single sign-on returns to (LoginCard's
// ssoCallbackPath). It takes the session the OIDC connection put in the
// fragment, only in the tab that started the sign-in, and emits "success";
// otherwise it says the sign-in did not complete and offers "back".
const props = defineProps<{
  session: SessionStore
}>()

const emit = defineEmits<{
  success: []
  back: []
}>()

const error = ref('')

onMounted(async () => {
  // The fragment and the nonce leave the address bar and the history at
  // once: a link can carry any fragment.
  const callback = takeSignInFragment(window.location.hash, window.location.search)
  window.history.replaceState(window.history.state, '', window.location.pathname)
  if (!callback) {
    error.value = 'This page finishes a single sign-on. Start the sign-in again.'
    return
  }
  if ('session' in callback) {
    endSignIn()
    await props.session.bootstrapEndpoints()
    props.session.adopt(callback.session)
    emit('success')
    return
  }
  error.value = callback.error === 'not-started'
    ? 'This sign-in was not started here. Start the sign-in again.'
    : 'Single sign-on did not complete. Start the sign-in again.'
})
</script>

<template>
  <div class="flex min-h-svh flex-col items-center justify-center gap-4 p-6 text-center">
    <p v-if="!error" class="text-muted-foreground" data-slot="signin-progress">Completing sign-in.</p>
    <template v-else>
      <p class="text-destructive" data-slot="signin-error">{{ error }}</p>
      <Button variant="outline" @click="emit('back')">Back to sign in</Button>
    </template>
  </div>
</template>
