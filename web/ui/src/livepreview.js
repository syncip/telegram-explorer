// The live view of a note: headings, bold text, links, checkboxes and pictures
// look finished, and the Markdown behind them appears where the cursor is. The
// text itself stays untouched, all of this is decoration.
import { syntaxTree } from '@codemirror/language'
import { Decoration, EditorView, ViewPlugin, WidgetType } from '@codemirror/view'
import { IMAGE, resolveNote, toggleTask } from './obsidian.js'

class Checkbox extends WidgetType {
  constructor(done) {
    super()
    this.done = done
  }
  eq(other) {
    return other.done === this.done
  }
  toDOM(view) {
    const box = document.createElement('input')
    box.type = 'checkbox'
    box.className = 'cm-task'
    box.checked = this.done
    box.setAttribute('aria-label', 'Erledigt')
    box.addEventListener('mousedown', (e) => e.preventDefault())
    box.addEventListener('click', (e) => {
      e.preventDefault()
      toggleTask(view, view.state.doc.lineAt(view.posAtDOM(box)).number - 1)
    })
    return box
  }
  ignoreEvent() {
    return true
  }
}

class Bullet extends WidgetType {
  eq() {
    return true
  }
  toDOM() {
    const el = document.createElement('span')
    el.className = 'cm-bullet'
    el.textContent = '•'
    return el
  }
}

class Rule extends WidgetType {
  eq() {
    return true
  }
  toDOM() {
    const el = document.createElement('span')
    el.className = 'cm-rule'
    return el
  }
}

class Picture extends WidgetType {
  constructor(target, folder, width) {
    super()
    this.target = target
    this.folder = folder
    this.width = width
  }
  eq(other) {
    return other.target === this.target && other.folder === this.folder && other.width === this.width
  }
  toDOM(view) {
    const box = document.createElement('span')
    box.className = 'cm-picture'
    box.textContent = this.target
    resolveNote(this.target, this.folder)
      .catch(() => null)
      .then((n) => {
        if (!n) {
          box.classList.add('missing')
          box.textContent = `„${this.target}“ nicht gefunden`
          return view.requestMeasure()
        }
        const img = document.createElement('img')
        img.alt = this.target
        if (this.width) img.width = this.width
        img.onload = () => view.requestMeasure()
        img.src = `/api/nodes/${n.id}/content?inline=1&v=${n.size}-${n.mtime}`
        box.replaceChildren(img)
      })
    return box
  }
  ignoreEvent() {
    return false
  }
}

const hide = Decoration.replace({})
const line = (cls) => Decoration.line({ class: cls })
const mark = (cls, attributes) => Decoration.mark({ class: cls, attributes })
const headings = [1, 2, 3, 4, 5, 6].map((n) => line(`cm-h cm-h${n}`))
const codeLine = line('cm-codeblock')
const quoteLine = line('cm-quote')
const tableLine = line('cm-tableline')
const propLine = line('cm-props')

function build(view, folder) {
  const { state } = view
  const { doc } = state
  const deco = []
  const lined = new Set()
  const add = (d, from, to = from) => deco.push(d.range(from, to))
  // Without focus the note looks finished everywhere.
  const touched = (from, to) => view.hasFocus && state.selection.ranges.some((r) => r.from <= to && r.to >= from)
  const touchedLine = (pos) => {
    const l = doc.lineAt(pos)
    return touched(l.from, l.to)
  }
  const eachLine = (from, to, d, cls) => {
    for (let pos = from; pos <= to; ) {
      const l = doc.lineAt(pos)
      if (!lined.has(cls + l.from)) {
        lined.add(cls + l.from)
        add(d, l.from)
      }
      pos = l.to + 1
    }
  }

  for (const { from, to } of view.visibleRanges) {
    const code = [] // where [[links]] and ==marks== mean nothing
    syntaxTree(state).iterate({
      from,
      to,
      enter(node) {
        const { name } = node
        const heading = /^(?:ATX|Setext)Heading(\d)$/.exec(name)
        if (heading) {
          eachLine(node.from, node.to, headings[heading[1] - 1], 'h')
          return
        }
        switch (name) {
          case 'Frontmatter':
            eachLine(node.from, Math.max(node.from, node.to - 1), propLine, 'p')
            code.push([node.from, node.to])
            return false
          case 'HeaderMark': {
            if (touchedLine(node.from)) return
            const l = doc.lineAt(node.from)
            const space = doc.sliceString(node.to, node.to + 1) === ' ' ? 1 : 0
            add(hide, node.from, Math.min(node.to + space, l.to))
            return
          }
          case 'StrongEmphasis':
            add(mark('cm-strong'), node.from, node.to)
            return
          case 'Emphasis':
            add(mark('cm-em'), node.from, node.to)
            return
          case 'Strikethrough':
            add(mark('cm-strike'), node.from, node.to)
            return
          case 'InlineCode':
            add(mark('cm-inline-code'), node.from, node.to)
            code.push([node.from, node.to])
            return
          case 'EmphasisMark':
          case 'StrikethroughMark':
            if (!touched(node.node.parent.from, node.node.parent.to)) add(hide, node.from, node.to)
            return
          case 'CodeMark':
            if (node.node.parent.name === 'InlineCode' && !touched(node.node.parent.from, node.node.parent.to)) add(hide, node.from, node.to)
            return
          case 'FencedCode':
          case 'CodeBlock':
            eachLine(node.from, node.to, codeLine, 'c')
            code.push([node.from, node.to])
            return
          case 'Table':
            eachLine(node.from, node.to, tableLine, 't')
            return
          case 'Blockquote':
            eachLine(node.from, node.to, quoteLine, 'q')
            return
          case 'QuoteMark':
            if (!touchedLine(node.from)) add(hide, node.from, node.to)
            return
          case 'HorizontalRule':
            if (!touched(node.from, node.to)) add(Decoration.replace({ widget: new Rule() }), node.from, node.to)
            return false
          case 'ListMark': {
            const next = node.node.nextSibling
            if (next?.name === 'Task') {
              if (!touched(node.from, next.from + 3)) add(hide, node.from, next.from)
            } else if (/^[-*+]$/.test(doc.sliceString(node.from, node.to)) && !touched(node.from, node.to)) {
              add(Decoration.replace({ widget: new Bullet() }), node.from, node.to)
            }
            return
          }
          case 'TaskMarker': {
            const done = /x/i.test(doc.sliceString(node.from, node.to))
            const l = doc.lineAt(node.from)
            if (done && node.to < l.to) add(mark('cm-done'), Math.min(node.to + 1, l.to - 1), l.to)
            if (!touched(node.node.parent.prevSibling?.from ?? node.from, node.to)) add(Decoration.replace({ widget: new Checkbox(done) }), node.from, node.to)
            return
          }
          case 'Image':
          case 'Link': {
            const url = node.node.getChild('URL')
            const marks = node.node.getChildren('LinkMark')
            if (!url || marks.length < 2) return
            code.push([node.from, node.to])
            const href = doc.sliceString(url.from, url.to).replace(/^<|>$/g, '')
            const label = [marks[0].to, marks[1].from]
            if (touched(node.from, node.to)) return false
            // Pictures from elsewhere are not loaded: that would tell their
            // server who reads the note, and the page's policy forbids it.
            const local = !/^[a-z][a-z\d+.-]*:/i.test(href)
            if (name === 'Image' && local && IMAGE.test(href)) {
              add(Decoration.replace({ widget: new Picture(decode(href), folder) }), node.from, node.to)
              return false
            }
            if (label[0] === label[1]) return false
            if (doc.lineAt(node.from).to < node.to) return false
            add(hide, node.from, label[0])
            add(mark('cm-open', local ? { 'data-note': decode(href) } : { 'data-href': href }), ...label)
            add(hide, label[1], node.to)
            return
          }
        }
      },
    })

    const free = (a, b) => !code.some(([x, y]) => a < y && b > x)
    for (let pos = from; pos <= to; ) {
      const l = doc.lineAt(pos)
      for (const m of l.text.matchAll(/(!?)\[\[([^\]\n]+)\]\]|==(?=\S)([^=\n]+)==/g)) {
        const start = l.from + m.index
        const end = start + m[0].length
        if (!free(start, end)) continue
        const active = touched(start, end)
        if (m[3]) {
          add(mark('cm-highlight'), start, end)
          if (!active) {
            add(hide, start, start + 2)
            add(hide, end - 2, end)
          }
          continue
        }
        if (active) continue
        const [target, alias] = m[2].split('|')
        const file = target.split('#')[0].trim()
        if (m[1] && IMAGE.test(file)) {
          const width = /^\d+$/.test(alias ?? '') ? Math.min(Number(alias), 2000) : 0
          add(Decoration.replace({ widget: new Picture(file, folder, width) }), start, end)
          continue
        }
        const text = end - 2 - (alias ?? target).length
        add(hide, start, text)
        add(mark('cm-open', { 'data-note': file }), text, end - 2)
        add(hide, end - 2, end)
      }
      pos = l.to + 1
    }
  }
  return Decoration.set(deco, true)
}

// A link, not window.open: the Android app hands these to the browser.
function openOutside(href) {
  Object.assign(document.createElement('a'), { href, target: '_blank', rel: 'noopener noreferrer' }).click()
}

function decode(href) {
  try {
    return decodeURIComponent(href)
  } catch {
    return href
  }
}

const theme = EditorView.baseTheme({
  '.cm-h': { fontWeight: '700', lineHeight: '1.35' },
  // The colours of the page, not those of the code theme.
  '.cm-h, .cm-h *': { color: 'var(--text) !important', textDecoration: 'none !important' },
  '.cm-h1': { fontSize: '1.75em' },
  '.cm-h2': { fontSize: '1.45em' },
  '.cm-h3': { fontSize: '1.22em' },
  '.cm-h4': { fontSize: '1.08em' },
  '.cm-strong': { fontWeight: '700' },
  '.cm-em': { fontStyle: 'italic' },
  '.cm-strike': { textDecoration: 'line-through' },
  '.cm-highlight': { background: 'color-mix(in srgb, #ffd43b 45%, transparent)', borderRadius: '3px' },
  '.cm-inline-code': { background: 'var(--hover)', borderRadius: '4px', padding: '1px 3px', fontFamily: 'var(--mono)', fontSize: '0.93em' },
  '.cm-codeblock': { background: 'var(--surface-2)', fontFamily: 'var(--mono)', fontSize: '0.93em' },
  // Fixed widths keep the columns of a table in line.
  '.cm-tableline': { fontFamily: 'var(--mono)', fontSize: '0.93em' },
  '.cm-tableline *': { color: 'inherit !important', textDecoration: 'none !important' },
  '.cm-props': { color: 'var(--muted)', fontFamily: 'var(--mono)', fontSize: '0.9em' },
  '.cm-quote': { borderLeft: '3px solid var(--accent)', paddingLeft: '14px !important', color: 'var(--muted)' },
  '.cm-open': { color: 'var(--accent)', textDecoration: 'underline', textUnderlineOffset: '3px', cursor: 'pointer' },
  '.cm-open *': { color: 'var(--accent) !important', textDecoration: 'none !important' },
  '.cm-done': { color: 'var(--muted)', textDecoration: 'line-through' },
  '.cm-task': { width: '1.05em', height: '1.05em', margin: '0 0.35em 0 0', verticalAlign: '-0.15em' },
  '.cm-bullet': { color: 'var(--accent)', display: 'inline-block', minWidth: '0.6em' },
  '.cm-rule': { display: 'inline-block', width: '100%', borderTop: '2px solid var(--line-strong)', verticalAlign: 'middle' },
  '.cm-picture img': { maxWidth: '100%', maxHeight: '60vh', borderRadius: '6px', verticalAlign: 'bottom' },
  '.cm-picture.missing': { color: 'var(--muted)', fontStyle: 'italic' },
})

/** The live view for a note in folder. onlink(target) opens another note. */
export function livePreview({ folder, onlink }) {
  return [
    theme,
    ViewPlugin.fromClass(
      class {
        constructor(view) {
          this.decorations = build(view, folder)
        }
        update(u) {
          if (u.docChanged || u.viewportChanged || u.selectionSet || u.focusChanged || syntaxTree(u.startState) !== syntaxTree(u.state)) {
            this.decorations = build(u.view, folder)
          }
        }
      },
      { decorations: (v) => v.decorations },
    ),
    EditorView.domEventHandlers({
      mousedown(e) {
        const link = e.button === 0 && e.target.closest?.('.cm-open')
        if (!link) return false
        e.preventDefault()
        if (link.dataset.note) onlink(link.dataset.note)
        else if (/^(https?|mailto):/i.test(link.dataset.href)) openOutside(link.dataset.href)
        return true
      },
    }),
  ]
}
