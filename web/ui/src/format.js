// Formatting commands for Markdown, shared by the toolbar and the keyboard.
import { EditorSelection } from '@codemirror/state'
import { toggleTask } from './obsidian.js'

/** Puts marks like ** around every selection or the word at the cursor, or takes them away. */
export const wrapWith = (mark, close = mark) => (view) => {
  const { state } = view
  const spec = state.changeByRange((range) => {
    const doc = state.doc
    let { from, to } = range
    if (range.empty) {
      const word = state.wordAt(from)
      if (word) ({ from, to } = word)
    }
    const n = mark.length
    const text = doc.sliceString(from, to)
    // "*" must not take half of a "**" away.
    const single = (at, char) => n > 1 || doc.sliceString(at, at + 1) !== char
    const outside =
      doc.sliceString(from - n, from) === mark && doc.sliceString(to, to + close.length) === close && single(from - n - 1, mark) && single(to + close.length, close)
    if (outside && from >= n) {
      return {
        changes: [
          { from: from - n, to: from },
          { from: to, to: to + close.length },
        ],
        range: EditorSelection.range(Math.max(range.anchor - n, from - n), Math.max(range.head - n, from - n)),
      }
    }
    if (text.length >= n + close.length && text.startsWith(mark) && text.endsWith(close) && (n > 1 || text[1] !== mark)) {
      return {
        changes: [
          { from, to: from + n },
          { from: to - close.length, to },
        ],
        range: EditorSelection.range(from, to - n - close.length),
      }
    }
    return {
      changes: [
        { from, insert: mark },
        { from: to, insert: close },
      ],
      range: range.empty ? EditorSelection.cursor(range.head + n) : EditorSelection.range(range.anchor + n, range.head + n),
    }
  })
  view.dispatch(state.update(spec, { scrollIntoView: true, userEvent: 'input.format' }))
  return true
}

function selectedLines(state) {
  const lines = new Map()
  for (const r of state.selection.ranges) {
    for (let pos = r.from; ; ) {
      const line = state.doc.lineAt(pos)
      lines.set(line.number, line)
      if (line.to >= r.to) break
      pos = line.to + 1
    }
  }
  return [...lines.values()]
}

const PREFIX = /^(\s*)(?:(#{1,6}) |([-*+]) (\[[ xX]\] )?|(\d+)[.)] )?/

const kinds = {
  bullet: { is: (m) => m[3] && !m[4], make: () => '- ' },
  task: { is: (m) => m[4], make: () => '- [ ] ' },
  number: { is: (m) => m[5], make: (i) => `${i + 1}. ` },
}

/** Makes the selected lines a list of a kind, or plain text again. */
export const toggleList = (kind) => (view) => {
  const { is, make } = kinds[kind]
  let lines = selectedLines(view.state)
  if (lines.length > 1) lines = lines.filter((l) => l.text.trim())
  const found = lines.map((l) => PREFIX.exec(l.text))
  const off = found.length > 0 && found.every(is)
  replacePrefixes(view, lines, (m, i) => m[1] + (off ? '' : make(i)), found)
  return true
}

/** Sets the heading level of the selected lines; the same level again or 0 removes it. */
export const heading = (level) => (view) => {
  const lines = selectedLines(view.state)
  const found = lines.map((l) => PREFIX.exec(l.text))
  const off = level === 0 || found.every((m) => m[2]?.length === level)
  replacePrefixes(view, lines, () => (off ? '' : '#'.repeat(level) + ' '), found)
  return true
}

function replacePrefixes(view, lines, prefix, found) {
  const changes = lines.map((l, i) => ({ from: l.from, to: l.from + found[i][0].length, insert: prefix(found[i], i) }))
  dispatchLines(view, changes)
}

// With the cursor at the start of a line, new marks go in front of it.
function dispatchLines(view, changes) {
  const set = view.state.changes(changes)
  view.dispatch({ changes: set, selection: view.state.selection.map(set, 1), scrollIntoView: true, userEvent: 'input.format' })
}

export function toggleQuote(view) {
  const lines = selectedLines(view.state)
  const off = lines.every((l) => /^>/.test(l.text))
  dispatchLines(
    view,
    lines.map((l) => (off ? { from: l.from, to: l.from + /^> ?/.exec(l.text)[0].length } : { from: l.from, insert: '> ' })),
  )
  return true
}

/** Turns a line into an open task, a done one, and back. */
export function cycleTask(view) {
  const lines = selectedLines(view.state)
  if (lines.some((l) => PREFIX.exec(l.text)[4])) {
    for (const l of lines) toggleTask(view, l.number - 1)
    return true
  }
  return toggleList('task')(view)
}

/** Turns the selection into a link, or its address if it is one. */
export function insertLink(view) {
  const { from, to } = view.state.selection.main
  const text = view.state.sliceDoc(from, to)
  const isUrl = /^(https?:\/\/|mailto:)\S+$/.test(text)
  const insert = isUrl ? `[](${text})` : `[${text}](https://)`
  const cursor = isUrl ? from + 1 : from + text.length + 3
  view.dispatch({
    changes: { from, to, insert },
    selection: isUrl ? { anchor: cursor } : { anchor: cursor, head: cursor + 8 },
    scrollIntoView: true,
    userEvent: 'input.format',
  })
  return true
}

/**
 * Inserts a block on lines of its own, below the selection: selected text
 * stays. Empty lines keep it apart from its neighbours, since "---" right
 * below text would turn that into a heading. select marks the part to type
 * over, cursor is where to go on typing without one.
 */
export function insertBlock(view, block, select, cursor = block.length) {
  const { doc, selection } = view.state
  const line = doc.lineAt(selection.main.to)
  const empty = !line.text.trim()
  const filled = (n) => n >= 1 && n <= doc.lines && doc.line(n).text.trim() !== ''
  const before = empty ? (filled(line.number - 1) ? '\n' : '') : '\n\n'
  const after = filled(line.number + 1) || line.number === doc.lines ? '\n' : ''
  const from = empty ? line.from : line.to
  const anchor = from + before.length + (select ? block.indexOf(select) : cursor)
  view.dispatch({
    changes: { from, to: line.to, insert: before + block + after },
    selection: { anchor, head: anchor + (select?.length ?? 0) },
    scrollIntoView: true,
    userEvent: 'input.format',
  })
  return true
}

export const insertTable = (view) => insertBlock(view, '| Spalte 1 | Spalte 2 |\n| --- | --- |\n|  |  |', 'Spalte 1')
export const insertRule = (view) => insertBlock(view, '---')

export function insertCode(view) {
  const { from, to } = view.state.selection.main
  const text = view.state.sliceDoc(from, to)
  if (text && !text.includes('\n')) return wrapWith('`')(view)
  if (text) {
    // The cursor goes behind the fence, where the language is typed.
    const start = view.state.doc.lineAt(from).from
    const end = view.state.doc.lineAt(to).to
    view.dispatch({
      changes: [
        { from: start, insert: '```\n' },
        { from: end, insert: '\n```' },
      ],
      selection: { anchor: start + 3 },
      scrollIntoView: true,
      userEvent: 'input.format',
    })
    return true
  }
  return view.state.wordAt(from) ? wrapWith('`')(view) : insertBlock(view, '```\n\n```', '', 4)
}

export const formatKeys = [
  { key: 'Mod-b', run: wrapWith('**'), preventDefault: true },
  { key: 'Mod-i', run: wrapWith('*'), preventDefault: true },
  { key: 'Mod-Shift-x', run: wrapWith('~~'), preventDefault: true },
  { key: 'Mod-Shift-h', run: wrapWith('=='), preventDefault: true },
  { key: 'Mod-e', run: insertCode, preventDefault: true },
  { key: 'Mod-k', run: insertLink, preventDefault: true },
  { key: 'Mod-l', run: cycleTask, preventDefault: true },
  { key: 'Mod-Enter', run: cycleTask, preventDefault: true },
  ...[0, 1, 2, 3, 4].map((n) => ({ key: `Mod-Alt-${n}`, run: heading(n), preventDefault: true })),
]
