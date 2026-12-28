// @bboxsys/ui/editor: the text editor of every app, its view and its
// comparison. An entry of its own, never part of the root barrel: these
// files import CodeMirror and Mermaid, which are optional peers, and an app
// that does not import this entry neither installs nor resolves them
// (entry.spec.ts keeps it so).
//
// The two that need CodeMirror at once are loaded when first shown, in
// chunks of their own, so a page that only renders a text with MarkdownView
// does not carry an editor. A ref to one reaches the component itself
// (focus, select) once it has loaded.
import { defineAsyncComponent } from 'vue'

export const MarkdownEditor = /* @__PURE__ */ defineAsyncComponent(() => import('./MarkdownEditor.vue'))
export const MarkdownCompare = /* @__PURE__ */ defineAsyncComponent(() => import('./MarkdownCompare.vue'))
export { default as MarkdownView } from './MarkdownView.vue'
// The title a wiki link names, for the handler of navigate-wikilink.
export { wikiTitle } from './wikiTitle'
