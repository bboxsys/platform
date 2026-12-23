// The modules of this architecture, in sidebar order. The first is the
// landing page.
import type { Architecture } from '../types'
import { overview } from './overview'
import { setup } from './setup'
import { theme } from './theme'
import { session } from './session'
import { components } from './components'
import { chat } from './chat'
import { renderedText } from './rendered-text'
import { docsGate } from './docs-gate'
import { releases } from './releases'

export const ui: Architecture = {
  id: 'ui',
  title: 'UI kit',
  tagline: '@bboxsys/ui, the shared console kit',
  icon: 'package',
  groups: ['Overview', 'Foundations', 'Session', 'Components', 'Operations'],
  modules: [overview, setup, theme, session, components, chat, renderedText, docsGate, releases],
}
