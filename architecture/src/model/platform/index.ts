// The platform's architecture: the Go module github.com/bboxsys/platform.
// The first module is the landing page.
import type { Architecture } from '../types'
import { overview } from './overview'
import { FOUNDATION_MODULES } from './foundation'
import { IDENTITY_MODULES } from './identity'
import { AI_MODULES } from './ai'
import { WORK_MODULES } from './work'

export const platform: Architecture = {
  id: 'platform',
  title: 'Platform',
  tagline: 'The control plane and its packages',
  icon: 'layers',
  // Sidebar headings, in order.
  groups: ['Overview', 'Foundation', 'Identity and trust', 'AI', 'Work and reach', 'Operations'],
  modules: [overview, ...FOUNDATION_MODULES, ...IDENTITY_MODULES, ...AI_MODULES, ...WORK_MODULES],
}
