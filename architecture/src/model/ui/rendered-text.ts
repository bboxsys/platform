// How text from anyone becomes HTML and charts without doing anything else.
import type { Module } from '../types'
import { fact, inZone, nodes, rel } from '../build'

export const renderedText: Module = {
  id: 'rendered-text',
  title: 'Rendered text',
  group: 'Components',
  icon: 'shield-check',
  summary: 'Text from a model, a note or an event is shown as HTML that asks nothing of another host and changes nothing around it.',
  artifacts: [
    {
      type: 'graph',
      id: 'pipeline',
      title: 'From Markdown to the page',
      summary: 'Two ways to the page, each with one gate: the sanitizer for HTML, the option filter for a chart.',
      zones: nodes('z-ui-kit'),
      nodes: [
        ...nodes('ui-untrusted', 'ui-marked', 'ui-page-html'),
        ...inZone('z-ui-kit', 'ui-markdown', 'ui-autolink', 'ui-sanitize', 'ui-chart-option', 'ui-chart'),
      ],
      relations: [
        rel('text-in', 'ui-untrusted', 'ui-markdown', 'text', 'As it is: nothing before this point is trusted to have cleaned it.'),
        rel('lex', 'ui-markdown', 'ui-marked', 'tokens', 'The text is split into blocks, and the blocks are made into HTML at the end.'),
        rel('links', 'ui-markdown', 'ui-autolink', 'app schemes', 'Bare addresses of the app\'s own schemes become links.', { status: 'optional' }),
        rel('sanitize', 'ui-markdown', 'ui-sanitize', 'HTML', 'Whatever Markdown or raw HTML in it made.'),
        rel('to-page', 'ui-sanitize', 'ui-page-html', 'safe HTML', 'The only HTML the component puts on the page.'),
        rel('chart', 'ui-markdown', 'ui-chart', 'echarts block', 'Only where the caller allows charts.', { status: 'optional' }),
        rel('filter', 'ui-chart', 'ui-chart-option', 'JSON', 'The block is parsed as JSON and rebuilt from what is allowed.'),
        rel('draw', 'ui-chart', 'ui-page-html', 'SVG', 'Drawn by ECharts in the theme\'s colors.'),
      ],
      steps: [
        { relation: 'text-in', title: 'Text arrives', summary: 'A reply, a note, a document, an event or a report.' },
        { relation: 'lex', title: 'Split into tokens', summary: 'marked reads it as GitHub\'s Markdown. An echarts block is set aside when charts are allowed.' },
        { relation: 'links', title: 'App addresses linked', summary: 'Only for schemes the app named, and each address is checked again.' },
        { relation: 'sanitize', title: 'Sanitized', summary: 'DOMPurify with the kit\'s settings and its own rules for classes, links and media.' },
        { relation: 'to-page', title: 'Shown', summary: 'The HTML goes on the page.' },
        { relation: 'filter', title: 'Chart filtered', summary: 'Keys that open or fetch something are dropped, at any depth.' },
        { relation: 'draw', title: 'Chart drawn', summary: 'An option that does not parse is shown as text, with the reason.' },
      ],
    },
    {
      type: 'reference',
      id: 'html-rules',
      title: 'What the sanitizer keeps',
      summary: 'What becomes of each part of a text\'s HTML.',
      columns: [
        { key: 'part', label: 'Part' },
        { key: 'result', label: 'What happens' },
        { key: 'why', label: 'Why' },
      ],
      rows: [
        { id: 'script', cells: { part: 'Scripts, event handlers, frames', result: 'Removed', why: 'They run' }, summary: 'DOMPurify\'s html profile has none of them.', sources: ['ui/src/lib/sanitize.ts'] },
        { id: 'style', cells: { part: 'style elements and attributes', result: 'Removed', why: 'A text changes nothing outside itself' }, summary: 'A text takes the app\'s look and brings none of its own.', sources: ['ui/src/lib/sanitize.ts'] },
        { id: 'forms', cells: { part: 'form, input, button, select, textarea, option', result: 'Removed', why: 'A text shows. It has no controls' }, summary: 'No form of a text\'s own appears among the app\'s.', sources: ['ui/src/lib/sanitize.ts'] },
        { id: 'dialog', cells: { part: 'dialog, open, popover', result: 'Removed', why: 'The browser itself lays them over the page' }, summary: 'The browser\'s own style is enough for that.', sources: ['ui/src/lib/sanitize.ts'] },
        { id: 'id', cells: { part: 'id attributes', result: 'Removed', why: 'A text changes nothing outside itself' }, summary: 'A text brings no id into the page.', sources: ['ui/src/lib/sanitize.ts'] },
        { id: 'class', cells: { part: 'class attributes', result: 'Kept for language-*, hljs, hljs-* and cm-lp-*', why: 'The app\'s own classes could lay the text over the page' }, summary: 'Those are the classes a renderer adds. No utility class of an app matches.', sources: ['ui/src/lib/sanitize.ts'] },
        { id: 'href', cells: { part: 'Links', result: 'Kept for http, https, mailto, the app\'s schemes, a path or a fragment', why: 'Other schemes run or read something' }, summary: 'Each opens in a new tab, with no opener and no referrer.', sources: ['ui/src/lib/sanitize.ts'] },
        { id: 'local-image', cells: { part: 'Images of the page\'s origin, or data:image', result: 'Kept', why: 'No other host is asked' }, summary: 'They are drawn in place.', sources: ['ui/src/lib/sanitize.ts'] },
        { id: 'remote-image', cells: { part: 'Images of another host', result: 'Turned into a link', why: 'Showing a text asks nothing of another host' }, summary: 'Nothing is fetched until the reader follows the link.', sources: ['ui/src/lib/sanitize.ts'] },
        { id: 'media', cells: { part: 'srcset, background, remote src and poster', result: 'Removed', why: 'They fetch' }, summary: 'The same rule for everything that is not an image.', sources: ['ui/src/lib/sanitize.ts'] },
      ],
    },
    {
      type: 'reference',
      id: 'chart-rules',
      title: 'What a chart may hold',
      summary: 'ECharts reads some strings of its option as HTML or as an address, so the option is rebuilt before it gets there.',
      columns: [
        { key: 'part', label: 'Part' },
        { key: 'result', label: 'What happens' },
      ],
      rows: [
        { id: 'top', cells: { part: 'Top-level keys', result: 'Fourteen are kept' }, summary: 'title, legend, grid, tooltip, xAxis, yAxis, radar, polar, angleAxis, radiusAxis, dataset, series, visualMap and color.', sources: ['ui/src/components/assistant/chartOption.ts'] },
        { id: 'formatter', cells: { part: 'A formatter that is a string', result: 'Dropped' }, summary: 'A tooltip would write it into the page as HTML.', sources: ['ui/src/components/assistant/chartOption.ts'] },
        { id: 'links', cells: { part: 'link, sublink, target, subtarget', result: 'Dropped' }, summary: 'A click on a title would open the address.', sources: ['ui/src/components/assistant/chartOption.ts'] },
        { id: 'images', cells: { part: 'image keys, image:// symbols, url( in a string', result: 'Dropped' }, summary: 'Each is a fetch. In a list the string becomes null, so that positions hold.', sources: ['ui/src/components/assistant/chartOption.ts'] },
        { id: 'fonts', cells: { part: 'Font keys', result: 'Kept as plain words and pixel sizes' }, summary: 'ECharts\' SVG painter writes them into a style attribute as they are.', sources: ['ui/src/components/assistant/chartOption.ts'] },
        { id: 'tooltip', cells: { part: 'Tooltips', result: 'Drawn as rich text' }, summary: 'At the top level and in every series and item. Never as HTML.', sources: ['ui/src/components/assistant/chartOption.ts'] },
        { id: 'data', cells: { part: 'Anything that is not JSON data', result: 'Dropped' }, summary: 'A function, a class instance, a __proto__ key, and anything more than 32 levels deep.', sources: ['ui/src/components/assistant/chartOption.ts'] },
      ],
    },
    {
      type: 'reference',
      id: 'functions',
      title: 'Functions',
      summary: 'What an app calls to render a text of its own, or to allow its own links.',
      columns: [
        { key: 'name', label: 'Export', mono: true },
        { key: 'does', label: 'Does' },
      ],
      rows: [
        { id: 'markdown', element: 'ui-markdown', cells: { name: 'AssistantMarkdown', does: 'Markdown to the page, sanitized' }, summary: 'For any text, not only an assistant\'s.', sources: ['ui/src/components/assistant/AssistantMarkdown.vue'] },
        { id: 'sanitize', element: 'ui-sanitize', cells: { name: 'sanitizeHTML(purify, html)', does: 'HTML to safe HTML' }, summary: 'The app passes the DOMPurify it imports.', sources: ['ui/src/lib/sanitize.ts'] },
        { id: 'schemes', element: 'ui-autolink', cells: { name: 'setAppLinkSchemes(names)', does: 'Allows links of installed apps' }, summary: 'For a scheme such as slack or sms. Each call replaces the list.', facts: [fact('Refused', 'javascript, vbscript, data, file, blob, filesystem, about, view-source', true)], notes: ['A name that is refused throws, and the list stays as it was.'], sources: ['ui/src/lib/sanitize.ts'] },
        { id: 'chart', element: 'ui-chart-option', cells: { name: 'safeChartOption(option)', does: 'A chart option to one that only draws' }, summary: 'For an app that draws a stored chart itself.', sources: ['ui/src/components/assistant/chartOption.ts'] },
      ],
    },
  ],
}
