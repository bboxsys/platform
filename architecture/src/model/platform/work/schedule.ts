import type { Module } from '../../types'
import { call, fact, inZone, nodes, rel, reply, self } from '../../build'

export const scheduleModule: Module = {
  id: 'schedule',
  title: 'Schedules',
  group: 'Work and reach',
  icon: 'calendar',
  summary: 'Cron expressions in a time zone, and a runner that never runs a thing twice at once.',
  artifacts: [
    {
      type: 'graph',
      id: 'structure',
      title: 'Structure',
      summary: 'Two functions, no state and no third-party package. A product keeps its own record of the last run if it needs one: the runner starts from now each time.',
      zones: [{ id: 'z-product' }],
      nodes: [
        ...nodes('config-file', 'wk-schedule-clock'),
        ...inZone('z-product', 'wk-schedule-parse', 'wk-schedule-run', 'wk-schedule-work'),
      ],
      relations: [
        rel('spec', 'config-file', 'wk-schedule-parse', 'expression, zone', 'From wherever the product keeps it. An error says what is wrong, so a bad one is refused when it is set.'),
        rel('next', 'wk-schedule-parse', 'wk-schedule-run', 'Next(after)', 'The first time strictly after the one given.'),
        rel('clock', 'wk-schedule-clock', 'wk-schedule-run', 'the time now', 'Read at least once a minute. One long timer would miss a machine that slept or a clock that was set.'),
        rel('call', 'wk-schedule-run', 'wk-schedule-work', 'calls', 'One call at a time.'),
      ],
    },
    {
      type: 'sequence',
      id: 'run',
      title: 'Running a schedule',
      summary: 'What is missed stays missed. A run that cannot start in time is skipped, so a machine that wakes up does not work through a night of runs.',
      participants: ['product-service', 'wk-schedule-run', 'wk-schedule-parse', 'wk-schedule-work'],
      messages: [
        call('product-service', 'wk-schedule-run', 'Run(ctx, s, fn)', 'Returns only when the context ends.'),
        call('wk-schedule-run', 'wk-schedule-parse', 'Next(now)', 'The time to wait for.'),
        reply('wk-schedule-parse', 'wk-schedule-run', 'a time', 'Or none, when no time matches within five years.'),
        self('wk-schedule-run', 'wait', 'Looking at the clock at least once a minute.'),
        call('wk-schedule-run', 'wk-schedule-work', 'fn(ctx)', 'Skipped when the call before still runs, or when it is more than a minute late.'),
        reply('wk-schedule-run', 'product-service', 'returns', 'After the context has ended and the running call has returned.'),
      ],
      frames: [{ tag: 'loop', title: 'until the context ends', from: 1, to: 4 }],
    },
    {
      type: 'reference',
      id: 'syntax',
      title: 'Syntax',
      summary: 'Five fields and four shorthands. Names of months and days are taken in any case.',
      columns: [
        { key: 'form', label: 'Form', mono: true },
        { key: 'means', label: 'Means' },
      ],
      rows: [
        { id: 'minute', cells: { form: 'field 1', means: 'Minute, 0 to 59' }, summary: 'Runs start on the minute.' },
        { id: 'hour', cells: { form: 'field 2', means: 'Hour, 0 to 23' }, summary: 'In the schedule\'s time zone.' },
        { id: 'dom', cells: { form: 'field 3', means: 'Day of the month, 1 to 31' }, summary: 'A day the named months never have is refused.' },
        { id: 'month', cells: { form: 'field 4', means: 'Month, 1 to 12 or jan to dec' }, summary: 'A number or a name.' },
        { id: 'dow', cells: { form: 'field 5', means: 'Day of the week, 0 to 7 or sun to sat' }, summary: '0 and 7 are both Sunday.' },
        { id: 'list', cells: { form: '1,15', means: 'A list' }, summary: 'Any of the values. Each may be a range.' },
        { id: 'range', cells: { form: '1-5', means: 'A range' }, summary: 'Both ends included.' },
        { id: 'step', cells: { form: '*/10', means: 'Every tenth' }, summary: 'Of the whole field or of a range.' },
        { id: 'from', cells: { form: '5/10', means: 'Every tenth from 5' }, summary: 'To the end of the field.' },
        { id: 'every', cells: { form: '@every 90m', means: 'A fixed interval' }, summary: 'A Go duration of at least one minute, counted from the run before.' },
        { id: 'short', cells: { form: '@hourly, @daily, @weekly', means: 'The start of each' }, summary: 'Shorthands for five fields.' },
      ],
    },
    {
      type: 'reference',
      id: 'edges',
      title: 'Edge cases',
      summary: 'What the parser and the runner do where a schedule could be read two ways.',
      columns: [{ key: 'case', label: 'Case' }, { key: 'does', label: 'What happens' }],
      rows: [
        { id: 'days', cells: { case: 'Both day fields are set', does: 'Either one matching is enough' }, summary: 'As in cron. A field that starts with a star does not count as set.', sources: ['schedule/schedule.go'] },
        { id: 'gap', cells: { case: 'A local time that does not exist', does: 'Skipped' }, summary: 'The hour the clocks jump over in spring.', sources: ['schedule/schedule.go'] },
        { id: 'twice', cells: { case: 'A local time that comes twice', does: 'Once, the first time' }, summary: 'The hour that repeats in autumn.', sources: ['schedule/schedule.go'] },
        { id: 'never', cells: { case: 'No time within five years', does: 'Next answers the zero time' }, summary: 'The caller checks for it.', sources: ['schedule/schedule.go'] },
        { id: 'overlap', cells: { case: 'The run before is not done', does: 'This one is skipped' }, summary: 'Runs never pile up.', sources: ['schedule/run.go'] },
        { id: 'late', cells: { case: 'More than a minute late', does: 'Skipped' }, summary: 'After a sleep the runner goes on with the next time.', facts: [fact('Catch-up', 'none')], sources: ['schedule/run.go'] },
      ],
    },
  ],
}
