// Shared libraries
export * from './lib/http'
// Saving a file an answer carries (a credentials file) under its name.
export * from './lib/download'
export * from './lib/format'
export * from './lib/geo'
export { cn } from './lib/utils'
export * from './composables/useAsync'
export * from './composables/usePolling'
export * from './composables/usePagedList'
export * from './composables/useTimeRange'
export * from './lib/objectTable'
export * from './lib/apitokenAuth'
// The fields of a stored credential's destination an edit would move,
// which the admin refuses to change without the secret.
export * from './lib/apitokenDestination'
export * from './lib/aiCredential'
// API keys: the client of the admin's key routes, and what a key's name and
// expiry may be and how its expiry reads. ApiKeysCard is over both.
export * from './lib/apiKeysApi'
export * from './lib/apiKeys'
// The assistant conversation API client (sessions, streamed runs, the
// selectable assistants); the components below render it.
export * from './lib/assistantApi'
// How the assistant's model picker labels and groups the models (the
// model gateway's aliases and the vault's credentials).
export * from './lib/assistantModels'
export * from './lib/docsSession'
export * from './lib/httpStatus'
// Opt-in: an app attaches focusPageScroll to its content root's click so
// keyboard scrolling returns to the page after a background click.
export * from './lib/pageScrollFocus'
// The one sanitizer configuration for text rendered as HTML, and the app's
// own link schemes it keeps (and Markdown links when bare).
export { appLinkSchemes, SANITIZE_CONFIG, sanitizeHTML, setAppLinkSchemes } from './lib/sanitize'
// The address of a link as the app's own router takes it, null for a link
// that leaves the app.
export { appLinkPath } from './lib/appLink'
// Sign-in through Google or an account's OIDC connection: the authorize
// routes by POST, the tab's pending sign-in, the OIDC callback's fragment.
export * from './lib/signin'
// The AI usage summary grouped by several fields and folded per field.
export * from './lib/usage'
// A time range of presets and custom days, for pages that filter by time.
export * from './lib/timeRange'

// Theme: the token bridge for canvas renderers, chart and tone helpers, and
// the persisted light/dark mode. The stylesheet itself is
// `@bboxsys/ui/theme.css`, imported from the app's CSS.
export * from './theme/tokens'
export * from './theme/chartTheme'
export * from './theme/tone'
export * from './theme/useTheme'

// Admin server API types and the session store every app signs in with
export * from './types/admin'
export * from './session/createSessionStore'
export { signInOf, signInRanOut } from './session/signedIn'

// Components
export { default as DataTable } from './components/DataTable.vue'
export type { Column } from './components/DataTable.vue'
// The standard table: a DataTable under the shared toolbar, with selection,
// bulk delete and paging. ObjectAction and ClearableSearchInput are the
// toolbar's own parts, for a view that lays out a toolbar without a table.
export { default as ObjectTable } from './components/ObjectTable.vue'
export { default as ObjectAction } from './components/ObjectAction.vue'
export type { ObjectActionKind } from './components/ObjectAction.vue'
export { default as ClearableSearchInput } from './components/ClearableSearchInput.vue'
export { default as ConfirmDialog } from './components/ConfirmDialog.vue'
export { default as PageHeader } from './components/PageHeader.vue'
export { default as TimeRangePicker } from './components/TimeRangePicker.vue'
export { default as PageTabs } from './components/PageTabs.vue'
export type { PageTab } from './components/PageTabs.vue'
export { default as StatusBadge } from './components/StatusBadge.vue'
export { default as AccentSurface } from './components/AccentSurface.vue'
export { default as AppNotice } from './components/AppNotice.vue'
// The accounts this browser is signed in to, for an app's account menu.
export { default as SignInMenuItems } from './components/SignInMenuItems.vue'
export { default as AppNoticeBand } from './components/AppNoticeBand.vue'
// A service moved to an address this page may not call: the offer to load it again.
export { default as MovedServiceNotice } from './components/MovedServiceNotice.vue'
export { default as MetricTile } from './components/MetricTile.vue'
export { default as TermList } from './components/TermList.vue'
export { default as ApiExplorer } from './components/api-explorer/ApiExplorer.vue'
export type { ApiService } from './components/api-explorer/ApiExplorer.vue'
export type { ApiOperation, OpenAPISpec, OperationRule } from './components/api-explorer/openapi'
// The explorer's rule for a session: a viewer runs the operations that read.
export { sessionOperationRule } from './components/api-explorer/openapi'
export { default as LoginCard } from './components/LoginCard.vue'
export { default as SignInCallback } from './components/SignInCallback.vue'
export { default as ServiceApiExplorer } from './components/ServiceApiExplorer.vue'
export { default as ApiTokenAuthFields } from './components/ApiTokenAuthFields.vue'
// The API keys of the signed-in user, of a service or of an account: listed,
// made (the secret shown once) and revoked.
export { default as ApiKeysCard } from './components/ApiKeysCard.vue'
// The release a console runs, and the way out for a tab left open across
// an upgrade: VersionLabel for the sidebar, recoverFromStaleBuild for the
// router.
export { default as VersionLabel } from './components/VersionLabel.vue'
export {
  runningVersion, sameRelease, versionDetail, versionWatch, useRunningVersion, VERSION_PATH, VERSION_CHECK_MS,
  type RunningVersion,
} from './lib/buildVersion'
export {
  recoverFromStaleBuild, onRouterError, isFailedPageLoad, RELOAD_AGAIN_AFTER_MS,
  type ErrorRouter, type StaleBuildDeps,
} from './lib/staleBuild'
export { default as ThemeToggle } from './components/ThemeToggle.vue'
// The AI assistant: a conversation with one assistant (page or panel
// layout), the drawer that hosts it beside an app's views with a picker
// for which assistant answers, and the Markdown-with-charts renderer of a
// reply.
export { default as AssistantChat } from './components/assistant/AssistantChat.vue'
export { default as AssistantDrawer } from './components/assistant/AssistantDrawer.vue'
export { ASSISTANT_DRAWER_WIDTH } from './components/assistant/drawer'
export { default as AssistantMarkdown } from './components/assistant/AssistantMarkdown.vue'
// A host's components for fenced blocks of its own languages in a reply.
export type { AssistantBlocks, AssistantBlockProps } from './components/assistant/AssistantMarkdown.vue'
export { safeChartOption } from './components/assistant/chartOption'
export { default as DocsGate } from './components/DocsGate.vue'
