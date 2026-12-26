import { createRouter, createWebHistory, type RouteRecordRaw } from 'vue-router'
import { useSessionStore } from '@/stores/session'
import { refusal, type Need } from '@/lib/access'
import { useBrandingStore } from '@/stores/branding'
import { recoverFromStaleBuild } from '@bboxsys/ui'

declare module 'vue-router' {
  interface RouteMeta {
    title?: string
    public?: boolean
    // Who the page is for; absent, any signed-in user. A child has its
    // parents' needs too.
    needs?: Need
    layout?: 'shell' | 'bare'
    // The view filters by the console's time range: the toolbar shows
    // its picker there.
    timeRange?: boolean
  }
}

const routes: RouteRecordRaw[] = [
  { path: '/', redirect: '/accounts' },
  { path: '/login', component: () => import('@/views/LoginView.vue'), meta: { title: 'Sign in', public: true, layout: 'bare' } },
  { path: '/oauth/callback', component: () => import('@/views/OAuthCallbackView.vue'), meta: { title: 'Signing in', public: true, layout: 'bare' } },
  { path: '/invite/accept', component: () => import('@/views/InviteAcceptView.vue'), meta: { title: 'Accept invitation', public: true, layout: 'bare' } },
  { path: '/accounts', component: () => import('@/views/AccountsView.vue'), meta: { title: 'Accounts', needs: 'superAdministrator' } },
  { path: '/accounts/new', component: () => import('@/views/AccountNewView.vue'), meta: { title: 'New account', needs: 'superAdministrator' } },
  {
    path: '/accounts/:accountId',
    component: () => import('@/views/AccountView.vue'),
    // Every tab reads what only an administrator of the account may.
    meta: { title: 'Account', needs: 'administrator' },
    children: [
      { path: '', redirect: to => `/accounts/${to.params.accountId}/users` },
      { path: 'users', component: () => import('@/views/account/UsersTab.vue') },
      { path: 'invitations', component: () => import('@/views/account/InvitationsTab.vue') },
      { path: 'sso', component: () => import('@/views/account/IdentityProviderTab.vue') },
      { path: 'services', component: () => import('@/views/account/ServicesTab.vue') },
      { path: 'agents', component: () => import('@/views/account/AgentsTab.vue') },
      { path: 'secrets', component: () => import('@/views/account/SecretsTab.vue') },
      { path: 'apikeys', component: () => import('@/views/account/ApiKeysTab.vue') },
    ],
  },
  { path: '/accounts/:accountId/users/new', component: () => import('@/views/UserNewView.vue'), meta: { title: 'New user', needs: 'administrator' } },
  { path: '/accounts/:accountId/users/:userId', component: () => import('@/views/UserView.vue'), meta: { title: 'User', needs: 'administrator' } },
  { path: '/accounts/:accountId/invitations/new', component: () => import('@/views/InvitationNewView.vue'), meta: { title: 'New invitation', needs: 'administrator' } },
  { path: '/accounts/:accountId/services/new', component: () => import('@/views/ServiceNewView.vue'), meta: { title: 'New service', needs: 'superAdministrator' } },
  { path: '/accounts/:accountId/agents/new', component: () => import('@/views/AgentNewView.vue'), meta: { title: 'New agent', needs: 'superAdministrator' } },
  { path: '/pki', component: () => import('@/views/PKIView.vue'), meta: { title: 'PKI', needs: 'superAdministrator' } },
  { path: '/operations/services', component: () => import('@/views/operations/ServicesView.vue'), meta: { title: 'Services', needs: 'superAdministrator' } },
  { path: '/operations/logs', component: () => import('@/views/operations/LogsView.vue'), meta: { title: 'Logs', needs: 'superAdministrator', timeRange: true } },
  { path: '/operations/stores', component: () => import('@/views/operations/StoreMetricsView.vue'), meta: { title: 'Store metrics', needs: 'superAdministrator' } },
  { path: '/operations/queue', component: () => import('@/views/operations/QueueView.vue'), meta: { title: 'Queue', needs: 'superAdministrator' } },
  { path: '/utilities', component: () => import('@/views/UtilitiesView.vue'), meta: { title: 'API explorer' } },
  { path: '/profile', component: () => import('@/views/ProfileView.vue'), meta: { title: 'Profile' } },
  { path: '/credentials', component: () => import('@/views/CredentialsView.vue'), meta: { title: 'Credentials' } },
  // Old name of the credentials page, kept so bookmarks and links still work.
  { path: '/tokens', redirect: '/credentials' },
  { path: '/assistant', component: () => import('@/views/AssistantView.vue'), meta: { title: 'Assistant' } },
  { path: '/ai/usage', component: () => import('@/views/ai/UsageView.vue'), meta: { title: 'AI usage', needs: 'superAdministrator', timeRange: true } },
  { path: '/ai/budgets', component: () => import('@/views/ai/BudgetsView.vue'), meta: { title: 'AI budgets', needs: 'superAdministrator' } },
  { path: '/ai/gateway', component: () => import('@/views/ai/GatewayView.vue'), meta: { title: 'Model gateway', needs: 'superAdministrator', timeRange: true } },
  { path: '/:pathMatch(.*)*', redirect: '/' },
]

export const router = createRouter({
  history: createWebHistory(),
  routes,
})

// A page file gone since an upgrade: load the address from the server,
// which answers the console it embeds now.
recoverFromStaleBuild(router)

// home is the first page the caller may open: a refused address and '/' end
// there. An account's pages are its administrators'.
function home(session: ReturnType<typeof useSessionStore>): string {
  if (session.isSuperAdmin) return '/accounts'
  return session.canAdminister ? `/accounts/${session.accountId}` : '/profile'
}

router.beforeEach(to => {
  const session = useSessionStore()
  if (to.meta.public) return true
  if (!session.isAuthenticated) return { path: '/login', query: { redirect: to.fullPath } }
  if (to.matched.some(r => refusal(session, r.meta.needs))) return home(session)

  // Tenant administrators only ever see their own account.
  const accountParam = to.params.accountId
  if (!session.isSuperAdmin && typeof accountParam === 'string' && accountParam !== session.accountId) return home(session)
  return true
})

router.afterEach(to => {
  document.title = useBrandingStore().documentTitle(to.meta.title)
})
