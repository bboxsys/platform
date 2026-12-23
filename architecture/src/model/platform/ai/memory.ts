import type { Module } from '../../types'
import { call, fact, inZone, rel, reply, self } from '../../build'

export const memoryModule: Module = {
  id: 'memory',
  title: 'Memory',
  group: 'AI',
  icon: 'note',
  summary: 'What an assistant keeps about a user between conversations: notes it writes, and facts it can find by meaning.',
  artifacts: [
    {
      type: 'graph',
      id: 'structure',
      title: 'Structure',
      summary: 'Memory belongs to one user of one account and stays in the instance. Notes work everywhere; facts need an embedding credential.',
      zones: [{ id: 'z-ai-instance' }, { id: 'z-outside' }],
      nodes: [
        ...inZone('z-ai-instance', 'ai-loop', 'ai-preamble', 'ai-memory-tool', 'ai-notes', 'ai-recall', 'ai-embedder', 'ai-rag-index'),
        ...inZone('z-outside', 'model-provider'),
      ],
      relations: [
        rel('start', 'ai-preamble', 'ai-loop', 'before the prompt', 'The model gets it in front of the user\'s words, and the transcript does not show it.'),
        rel('notes', 'ai-preamble', 'ai-notes', 'first message', 'Notes in path order until 4 KiB; the rest by name.'),
        rel('facts', 'ai-preamble', 'ai-recall', 'every message', 'The five facts nearest to the prompt.', { status: 'optional' }),
        rel('tool', 'ai-loop', 'ai-memory-tool', 'memory', 'The model reads and edits its notes as files.'),
        rel('files', 'ai-memory-tool', 'ai-notes', 'view, create, edit', 'Within /memories of this user.'),
        rel('remember', 'ai-loop', 'ai-recall', 'remember, recall', 'One fact at a time.', { status: 'optional' }),
        rel('embed', 'ai-recall', 'ai-embedder', 'a vector', 'With the caller\'s own embedding credential.', { status: 'optional' }),
        rel('server', 'ai-embedder', 'model-provider', '/embeddings', 'The fact\'s text goes to the embedding provider.', { status: 'optional' }),
        rel('index', 'ai-recall', 'ai-rag-index', 'the user\'s facts', 'In the account\'s memory collection, filtered by the user.', { status: 'optional' }),
      ],
    },
    {
      type: 'sequence',
      id: 'conversation',
      title: 'Remembering across conversations',
      summary: 'A fact told in one conversation comes back in the next without being asked for.',
      participants: ['user', 'ai-loop', 'ai-memory-tool', 'ai-recall', 'ai-preamble', 'ai-notes'],
      messages: [
        call('user', 'ai-loop', 'something to keep', 'In a first conversation.'),
        call('ai-loop', 'ai-memory-tool', 'create or str_replace', 'str_replace needs exactly one match, so an edit never lands in the wrong place.'),
        call('ai-memory-tool', 'ai-notes', 'write', 'At most 64 KiB in a file.'),
        call('ai-loop', 'ai-recall', 'remember', 'Where there is an embedding credential.'),
        call('user', 'ai-loop', 'a new conversation', 'Later, with an empty history.'),
        call('ai-loop', 'ai-preamble', 'what is known', 'Built before the first model turn.'),
        call('ai-preamble', 'ai-notes', 'the notes', 'On a session\'s first message alone.'),
        call('ai-preamble', 'ai-recall', 'facts for this prompt', 'Four times as many candidates as asked, then ordered by similarity and age.', [fact('Half-life', '30 days'), fact('Least weight of age', '0.1')]),
        reply('ai-preamble', 'ai-loop', 'one block', 'In front of the user\'s words.'),
        self('ai-loop', 'answers with it', 'The notes stay in the history, so later messages do not repeat them.'),
      ],
      frames: [
        { tag: 'opt', title: 'with an embedding credential', from: 3, to: 3 },
      ],
    },
    {
      type: 'reference',
      id: 'kinds',
      title: 'Notes and facts',
      summary: 'The two kinds of memory side by side.',
      columns: [{ key: 'what', label: 'Subject' }, { key: 'notes', label: 'Notes' }, { key: 'facts', label: 'Facts' }],
      rows: [
        { id: 'kept', cells: { what: 'Kept in', notes: 'the instance store, ai.db', facts: 'the index, one collection for each account' }, summary: 'Facts carry the user\'s id and every search filters by it.', sources: ['ai/memory/notes.go', 'ai/memory/recall.go'] },
        { id: 'needs', cells: { what: 'Needs', notes: 'nothing', facts: 'an embedding credential' }, summary: 'Without one the remember and recall tools are not offered.', sources: ['ai/instance/tools.go'] },
        { id: 'tools', cells: { what: 'Tools', notes: 'memory', facts: 'remember, recall' }, summary: 'memory and remember are writes that never wait for AllowWrites.', element: 'ai-memory-tool', sources: ['ai/instance/instance.go'] },
        { id: 'found', cells: { what: 'Given to the model', notes: 'on the first message', facts: 'on every message, the five nearest' }, summary: 'A run through Service.Turn gets the same.', element: 'ai-preamble', sources: ['ai/service.go', 'ai/instance/tools.go'] },
        { id: 'native', cells: { what: 'Provider support', notes: 'Anthropic\'s native memory tool, for Claude models', facts: 'none' }, summary: 'Elsewhere the same tool goes with a schema and a description.', sources: ['ai/anthropic/provider.go'] },
        { id: 'viewer', cells: { what: 'For a viewer', notes: 'read and written', facts: 'read and written' }, summary: 'They are the viewer\'s own, and nothing of the account changes.', sources: ['ai/tool.go', 'ai/instance/instance.go'] },
      ],
    },
  ],
}
