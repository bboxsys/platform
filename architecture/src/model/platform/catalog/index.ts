// Every element of the platform's architecture, defined once. Each area
// keeps its own file; a view names elements by id, whichever file they are
// in, so a component on the overview and in its own module is one record.
//
// Nothing here names an installation: ports are the defaults, hosts are
// example.com, and everything else is what the code does.
import type { Element } from '../../types'
import { FOUNDATION_ELEMENTS } from './foundation'
import { IDENTITY_ELEMENTS } from './identity'
import { AI_ELEMENTS } from './ai'
import { WORK_ELEMENTS } from './work'

export const PLATFORM_ELEMENTS: Element[] = [
  ...FOUNDATION_ELEMENTS, ...IDENTITY_ELEMENTS, ...AI_ELEMENTS, ...WORK_ELEMENTS,
]
