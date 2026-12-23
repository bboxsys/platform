// The modules of this area, in sidebar order.
import type { Module } from '../../types'
import { identityModule } from './identity'
import { signinModule } from './signin'
import { accessModule } from './access'
import { apikeysModule } from './apikeys'
import { serviceIdentitiesModule } from './service-identities'
import { permissionsModule } from './permissions'
import { vaultModule } from './vault'
import { pkiModule } from './pki'

export const IDENTITY_MODULES: Module[] = [
  identityModule,
  signinModule,
  accessModule,
  apikeysModule,
  serviceIdentitiesModule,
  permissionsModule,
  vaultModule,
  pkiModule,
]
