// The modules of this area, in sidebar order.
import type { Module } from '../../types'
import { agentsModule } from './agents'
import { agentSecretsModule } from './agent-secrets'
import { nodesModule } from './nodes'
import { jobsModule } from './jobs'
import { queuesModule } from './queues'
import { scheduleModule } from './schedule'
import { telegramModule } from './telegram'
import { emailModule } from './email'
import { clientModule } from './client'

export const WORK_MODULES: Module[] = [
  agentsModule, agentSecretsModule, nodesModule, jobsModule, queuesModule,
  scheduleModule, telegramModule, emailModule, clientModule,
]
