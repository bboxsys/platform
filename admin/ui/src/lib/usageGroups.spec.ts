import { expect, it } from 'vitest'
import { emptyUsageTotals, type AIUsageGroup } from '@bboxsys/ui'
import { foldUsage, onBehalfText } from './usageGroups'

it('folds by the on-behalf fields, with a dash for the calls that name nobody', () => {
  const group = (values: Record<string, string>, runs: number) =>
    ({ key: Object.values(values).join('|'), values, totals: { ...emptyUsageTotals(), runs } }) as AIUsageGroup
  const rows = foldUsage([
    group({ model: 'a', on_behalf_account: '' }, 5),
    group({ model: 'a', on_behalf_account: 'A1' }, 2),
    group({ model: 'b', on_behalf_account: 'A1' }, 1),
  ], 'on_behalf_account')
  expect(rows.map(r => [onBehalfText(r.key), r.totals.runs])).toEqual([['-', 5], ['A1', 3]])
})
