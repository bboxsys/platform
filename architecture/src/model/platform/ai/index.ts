// The modules of this area, in sidebar order.
import type { Module } from '../../types'
import { assistantModule } from './assistant'
import { assistantBudgetsModule } from './assistant-budgets'
import { providersModule } from './providers'
import { gatewayModule } from './gateway'
import { gatewaySpendModule } from './gateway-spend'
import { toolsModule } from './tools'
import { memoryModule } from './memory'
import { usageModule } from './usage'
import { retrievalModule } from './retrieval'
import { vectorModule } from './vector'
import { keywordModule } from './keyword'

export const AI_MODULES: Module[] = [
  assistantModule, assistantBudgetsModule, providersModule, gatewayModule, gatewaySpendModule, toolsModule, memoryModule,
  usageModule, retrievalModule, vectorModule, keywordModule,
]
