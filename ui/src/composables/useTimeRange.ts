import { computed, type Ref } from 'vue'
import { useStorage } from '@vueuse/core'
import {
  DEFAULT_TIME_RANGE, readTimeRange, resolveTimeRange, timeRangeLabel, timeRangePhrase,
  type ResolvedTimeRange, type TimeRange,
} from '../lib/timeRange'

// The console's one time range: what the toolbar's picker sets and every
// view that filters by time reads. Kept in the browser's local storage, so
// it outlives a reload, a restart of the browser and of the computer, and
// is the same in every tab of the console's origin (a change in one tab
// reaches the others). A value that cannot be read is the default.
export const TIME_RANGE_STORAGE_KEY = 'bboxsys.timeRange'

let stored: Ref<TimeRange> | null = null

function store(): Ref<TimeRange> {
  if (!stored) {
    stored = useStorage<TimeRange>(TIME_RANGE_STORAGE_KEY, DEFAULT_TIME_RANGE, undefined, {
      serializer: {
        read: raw => {
          try {
            return readTimeRange(JSON.parse(raw))
          } catch {
            return DEFAULT_TIME_RANGE
          }
        },
        write: v => JSON.stringify(v),
      },
      listenToStorageChanges: true,
    })
  }
  return stored
}

export interface UseTimeRange {
  // The chosen range; set it to choose another.
  range: Ref<TimeRange>
  // Its label ("Past 7 days", "Dec 1 to Dec 10, 2026") and its phrase for
  // empty states ("in the past 7 days").
  label: Readonly<Ref<string>>
  phrase: Readonly<Ref<string>>
  // A stable key of the choice, to watch: a new choice changes it.
  key: Readonly<Ref<string>>
  // The times the range covers now; a preset's end is now (no until).
  resolve: () => ResolvedTimeRange
  // The same as ISO strings, for the API's since and until.
  since: () => string
  until: () => string | undefined
}

export function useTimeRange(): UseTimeRange {
  const range = store()
  return {
    range,
    label: computed(() => timeRangeLabel(range.value)),
    phrase: computed(() => timeRangePhrase(range.value)),
    key: computed(() => JSON.stringify(range.value)),
    resolve: () => resolveTimeRange(range.value),
    since: () => resolveTimeRange(range.value).since.toISOString(),
    until: () => resolveTimeRange(range.value).until?.toISOString(),
  }
}
