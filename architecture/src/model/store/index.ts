// The modules of this architecture, in sidebar order. The first is the
// landing page.
import type { Architecture } from '../types'
import { overview } from './overview'
import { keysModule } from './keys'
import { documentsModule } from './documents'
import { transactionsModule } from './transactions'
import { durabilityModule } from './durability'
import { backupModule } from './backup'
import { metricsModule } from './metrics'
import { limitsModule } from './limits'

export const store: Architecture = {
  id: 'store',
  title: 'Store',
  tagline: 'The document store on BadgerDB',
  icon: 'database',
  groups: ['Overview', 'Data', 'Operations', 'Reference'],
  modules: [
    overview, keysModule, documentsModule, transactionsModule,
    durabilityModule, backupModule, metricsModule, limitsModule,
  ],
}
