// The modules of this area, in sidebar order.
import type { Module } from '../../types'
import { process } from './process'
import { config } from './config'
import { servers } from './servers'
import { api } from './api'
import { controller } from './controller'
import { natsapi } from './natsapi'
import { console } from './console'
import { observability } from './observability'
import { data } from './data'
import { docsite } from './docsite'
import { release } from './release'

export const FOUNDATION_MODULES: Module[] = [
  process, config, servers, api, controller, natsapi,
  console, observability, data, docsite, release,
]
