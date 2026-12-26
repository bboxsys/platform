import { foldUsageGroups, type AIUsageGroup, type AIUsageGroupBy } from '@bboxsys/ui'
import type { UsageGroupField } from '@/api/admin'

// The kit's foldUsageGroups for every field the summary groups by. It reads
// a group's values by name; only its type does not list the two on-behalf
// fields.
export function foldUsage(groups: AIUsageGroup[], field: UsageGroupField): AIUsageGroup[] {
  return foldUsageGroups(groups, field as AIUsageGroupBy)
}

// The group of the records that name nobody: assistant runs, and gateway
// calls without the caller's headers.
export const ON_BEHALF_NONE = '-'

export function onBehalfText(key: string): string {
  return key || ON_BEHALF_NONE
}
