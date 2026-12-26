// The editor is loaded on first use, so the explorer itself stays small.
import { EditorView, basicSetup } from 'codemirror'
import { EditorState, Compartment, Prec } from '@codemirror/state'
import { keymap } from '@codemirror/view'
import { indentWithTab, redo, redoDepth, undo, undoDepth } from '@codemirror/commands'
import { openSearchPanel } from '@codemirror/search'
import { LanguageDescription } from '@codemirror/language'
import { languages } from '@codemirror/language-data'
import { oneDark } from '@codemirror/theme-one-dark'
import { markdown, markdownLanguage } from '@codemirror/lang-markdown'
import { yamlFrontmatter } from '@codemirror/lang-yaml'
import { unifiedMergeView } from '@codemirror/merge'
import MarkdownIt from 'markdown-it'
import { formatKeys } from './format.js'
import { livePreview } from './livepreview.js'
import { forgetNotes, obsidianExtensions, obsidianMarkdown, renderProps, resolveNote, splitFrontmatter, toggleTask } from './obsidian.js'

export const isNote = (name) => /\.(md|markdown|mdx)$/i.test(name)

// Notes are Markdown with everything Obsidian knows: tables, checklists, code
// blocks in their own colours and properties at the top.
const noteLanguage = () => yamlFrontmatter({ content: markdown({ base: markdownLanguage, codeLanguages: languages }) })

// Endings the language list does not know by itself.
const ALIASES = { canvas: 'json', jsonc: 'json', json5: 'json', jsonl: 'json', svg: 'xml', env: 'properties', conf: 'properties', cfg: 'properties', service: 'properties', editorconfig: 'properties', zsh: 'sh', fish: 'sh', base: 'yaml', tf: 'json', psm1: 'ps1', mod: 'go' }

/** Finds the language of a file by its name, or null for plain text. */
export function languageOf(name) {
  if (isNote(name)) return { name: 'Markdown', load: async () => noteLanguage() }
  const ext = name.toLowerCase().split('.').pop()
  return LanguageDescription.matchFilename(languages, ALIASES[ext] ? `x.${ALIASES[ext]}` : name)
}

const german = EditorState.phrases.of({
  Find: 'Suchen',
  Replace: 'Ersetzen durch',
  next: 'Weiter',
  previous: 'Zurück',
  all: 'Alle',
  'match case': 'Groß/klein',
  regexp: 'Regulärer Ausdruck',
  'by word': 'Ganze Wörter',
  replace: 'Ersetzen',
  'replace all': 'Alle ersetzen',
  close: 'Schließen',
  'current match': 'aktueller Treffer',
  'replaced $ matches': '$ Treffer ersetzt',
  'replaced match on line $': 'Treffer in Zeile $ ersetzt',
  'on line': 'in Zeile',
  'Go to line': 'Gehe zu Zeile',
  go: 'Los',
  'Control character': 'Steuerzeichen',
  'Selection deleted': 'Auswahl gelöscht',
  Completions: 'Vorschläge',
  'Fold line': 'Einklappen',
  'Unfold line': 'Ausklappen',
  'folded code': 'eingeklappter Abschnitt',
  unfold: 'ausklappen',
  to: 'bis',
  '$ unchanged lines': '$ unveränderte Zeilen',
  '$ more lines': '$ weitere Zeilen',
})

const darkQuery = () => {
  const t = document.documentElement.dataset.theme
  return t ? t === 'dark' : matchMedia('(prefers-color-scheme: dark)').matches
}

const baseTheme = EditorView.theme({
  '&': { height: '100%', fontSize: 'var(--editor-font, 14px)' },
  '&.cm-focused': { outline: 'none' },
  '.cm-scroller': { fontFamily: 'var(--mono)', lineHeight: '1.55' },
  // Room at the top for the name above another device's cursor in line 1.
  '.cm-content': { paddingTop: '1.3em', paddingBottom: '40vh' },
  '.cm-panels': { background: 'var(--surface-2)', color: 'var(--text)', borderColor: 'var(--line)', fontSize: '14px', fontFamily: 'system-ui, sans-serif' },
  '.cm-panel.cm-search': { padding: '8px 34px 8px 10px' },
  '.cm-panel.cm-search [name=close]': { fontSize: '20px', padding: '4px 10px', color: 'var(--text)' },
  '.cm-panel.cm-search label': { display: 'inline-flex', alignItems: 'center', gap: '5px', fontSize: '13px' },
  '.cm-textfield': { height: '32px', fontSize: '14px', background: 'var(--field)', borderColor: 'var(--control-line)', borderRadius: '6px', padding: '0 8px' },
  '.cm-button': { height: '32px', fontSize: '13px', background: 'var(--surface)', color: 'var(--text)', border: '1px solid var(--control-line)', borderRadius: '6px', backgroundImage: 'none' },
})

// In the live view a note reads like a page: its own font and a column width.
const pageTheme = EditorView.theme({
  '.cm-scroller': { fontFamily: "'Segoe UI Variable Text', 'Segoe UI', system-ui, -apple-system, sans-serif", lineHeight: '1.65' },
  '.cm-content': { maxWidth: '860px', margin: '0 auto', padding: '1.3em 24px 40vh' },
  '.cm-gutters': { display: 'none' },
  '.cm-activeLine': { backgroundColor: 'transparent' },
})

/**
 * Creates an editor in parent for a live session (see collab.js). view holds
 * the options live, wrap and spell. onchange runs on every edit, onstate also
 * when the cursor moves, onsave on Ctrl+S, onfiles(files, pos) when files are
 * pasted or dropped.
 */
export function createEditor(parent, { live, name, folder, options, onchange, onstate, onsave, onlink, onfiles }) {
  const note = isNote(name)
  const theme = new Compartment()
  const looks = new Compartment()
  const lang = new Compartment()
  let current = { ...options }
  let language = note ? noteLanguage() : []
  const look = () => [
    current.wrap || (note && current.live) ? EditorView.lineWrapping : [],
    note && current.live ? [livePreview({ folder, onlink }), pageTheme] : [],
    EditorView.contentAttributes.of({ spellcheck: current.spell ? 'true' : 'false', autocorrect: current.spell ? 'on' : 'off', autocapitalize: note ? 'sentences' : 'off', 'aria-label': name }),
  ]
  const take = (data, pos) => {
    const files = [...(data?.files ?? [])]
    if (!onfiles || !note || !files.length) return false
    onfiles(files, pos)
    return true
  }
  // Runs again when the session starts over, so it reads the options of now.
  const make = (doc, extra) =>
    EditorState.create({
      doc,
      // Below the properties: text put above them would make them invalid.
      selection: { anchor: note ? (/^---\n(?:[^]*?\n)?---(?:\n|$)/.exec(doc)?.[0].length ?? 0) : 0 },
      extensions: [
        german,
        note ? Prec.high(keymap.of(formatKeys)) : [],
        basicSetup,
        keymap.of([indentWithTab, { key: 'Mod-s', preventDefault: true, run: () => (onsave?.(), true) }, { key: 'Mod-h', preventDefault: true, run: openSearchPanel }]),
        lang.of(language),
        note ? obsidianExtensions({ onlink, folder }) : [],
        // Before the base theme, so the fonts of the live view win.
        looks.of(look()),
        baseTheme,
        theme.of(darkQuery() ? oneDark : []),
        EditorView.domEventHandlers({
          paste: (e, v) => {
            // Office programs add a picture of the copied text; text wins.
            if (e.clipboardData?.types.includes('text/plain') || !take(e.clipboardData, v.state.selection.main.from)) return false
            e.preventDefault()
            return true
          },
          drop: (e, v) => {
            if (!take(e.dataTransfer, v.posAtCoords({ x: e.clientX, y: e.clientY }) ?? v.state.selection.main.from)) return false
            e.preventDefault()
            return true
          },
        }),
        EditorView.updateListener.of((u) => {
          live.changed(u)
          if (u.docChanged) onchange?.()
          if (u.docChanged || u.selectionSet) onstate?.()
        }),
        extra,
      ],
    })
  const view = new EditorView({ parent, state: make(live.doc, live.extensions()) })
  live.attach(view, make)
  let gone = false
  if (!note) {
    languageOf(name)
      ?.load()
      .then((support) => {
        language = support
        if (!gone) view.dispatch({ effects: lang.reconfigure(support) })
      })
      .catch(() => {}) // plain text then
  }
  const media = matchMedia('(prefers-color-scheme: dark)')
  const follow = () => view.dispatch({ effects: theme.reconfigure(darkQuery() ? oneDark : []) })
  media.addEventListener('change', follow)
  const observer = new MutationObserver(follow)
  observer.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] })
  return {
    view,
    text: () => view.state.doc.toString(),
    set(options) {
      current = { ...current, ...options }
      view.dispatch({ effects: looks.reconfigure(look()) })
    },
    run(command) {
      view.focus()
      command(view)
    },
    search: () => openSearchPanel(view),
    undo: () => (undo(view), view.focus()),
    redo: () => (redo(view), view.focus()),
    // What the status bar and the toolbar show.
    info() {
      const { state } = view
      const { main } = state.selection
      const line = state.doc.lineAt(main.head)
      return { line: line.number, column: main.head - line.from + 1, selected: state.selection.ranges.reduce((n, r) => n + r.to - r.from, 0), undo: undoDepth(state) > 0, redo: redoDepth(state) > 0 }
    },
    goTo(number) {
      const line = view.state.doc.line(Math.min(number, view.state.doc.lines))
      view.dispatch({ selection: { anchor: line.from }, effects: EditorView.scrollIntoView(line.from, { y: 'start', yMargin: 40 }) })
      view.focus()
    },
    focus: () => view.focus(),
    destroy() {
      gone = true
      media.removeEventListener('change', follow)
      observer.disconnect()
      view.destroy()
    },
  }
}

/** Shows what changed from the text before to after, for the version history. */
export function showDiff(parent, before, after) {
  const view = new EditorView({
    parent,
    state: EditorState.create({
      doc: after,
      extensions: [
        german,
        baseTheme,
        EditorView.lineWrapping,
        EditorState.readOnly.of(true),
        EditorView.editable.of(false),
        darkQuery() ? oneDark : [],
        unifiedMergeView({ original: before, mergeControls: false, gutter: true, collapseUnchanged: { margin: 3, minSize: 6 } }),
      ],
    }),
  })
  return () => view.destroy()
}

/** The headings of a note with their line numbers; code blocks have none. */
export function headingsOf(doc) {
  const out = []
  let fence = null
  for (let i = 1, iter = doc.iterLines(); !iter.next().done; i++) {
    const text = iter.value
    const f = /^\s{0,3}(`{3,}|~{3,})/.exec(text)
    if (f && (!fence || (f[1][0] === fence[0] && f[1].length >= fence.length))) {
      fence = fence ? null : f[1]
      continue
    }
    const m = !fence && /^(#{1,6})\s+(.+?)\s*#*$/.exec(text)
    if (m) out.push({ line: i, level: m[1].length, text: m[2].replace(/[*_`~=]{1,3}(\S.*?)[*_`~=]{1,3}/g, '$1').replace(/\[\[(?:[^\]|]*\|)?([^\]]*)\]\]/g, '$1') })
  }
  return out
}

export { joinLive } from './collab.js'

// Raw HTML stays text and javascript: links are refused, so a document
// cannot run script in the explorer.
const md = new MarkdownIt({ html: false, linkify: true, breaks: true })
const defaultLink = md.renderer.rules.link_open ?? ((tokens, idx, options, env, self) => self.renderToken(tokens, idx, options))
// Addresses without a scheme mean files next to the note. As plain addresses
// they would reach this server with the session of whoever reads the note.
const isLocal = (href) => !/^[a-z][a-z\d+.-]*:/i.test(href) && !href.startsWith('//')
const fileOf = (href) => {
  try {
    href = decodeURIComponent(href)
  } catch {}
  return href.split(/[?#]/)[0]
}
md.renderer.rules.image = (tokens, idx) => {
  const { escapeHtml } = md.utils
  const src = tokens[idx].attrGet('src') ?? ''
  const alt = escapeHtml(tokens[idx].content)
  // Pictures of other servers are not loaded: that would tell them who reads.
  if (!isLocal(src)) return `<a href="${escapeHtml(src)}" target="_blank" rel="noopener noreferrer">${alt || escapeHtml(src)}</a>`
  return `<img class="embed" data-note="${escapeHtml(fileOf(src))}" alt="${alt}">`
}
md.renderer.rules.link_open = (tokens, idx, options, env, self) => {
  const href = tokens[idx].attrGet('href') ?? ''
  if (isLocal(href)) {
    tokens[idx].attrSet('href', '#')
    tokens[idx].attrJoin('class', 'wikilink')
    tokens[idx].attrSet('data-note', fileOf(href))
    return self.renderToken(tokens, idx, options)
  }
  tokens[idx].attrSet('target', '_blank')
  tokens[idx].attrSet('rel', 'noopener noreferrer')
  return defaultLink(tokens, idx, options, env, self)
}

md.use(obsidianMarkdown)

// Frontmatter shows as a table; checkboxes know their line in the whole file.
export function renderMarkdown(text) {
  const { props, body, lines } = splitFrontmatter(text)
  return renderProps(props, md.utils.escapeHtml) + md.render(body, { lineOffset: lines })
}

export { forgetNotes, resolveNote, toggleTask }
