<script>
  import { untrack } from 'svelte'
  import { formatSize, uploadSmall } from './api.js'
  import { isApp } from './native.js'
  import Dialog from './Dialog.svelte'
  import EditorHistory from './EditorHistory.svelte'
  import EditorTools from './EditorTools.svelte'
  import Icon from './Icon.svelte'

  // Everyone who opens the file edits the same text live; the server stores it.
  // onopen(node) switches to another note, for a clicked [[link]].
  let { node: opened, onclose, onsaved, onopen, standalone = false } = $props()

  const OPEN_LIMIT = 5 << 20
  const fontRaw = Number(new URLSearchParams(location.search).get('font')) || 0
  const fontParam = fontRaw ? Math.min(32, Math.max(10, fontRaw)) : 0
  const OPTIONS_KEY = 'telex-editor'
  // The Android app's editor window has no file dialog.
  const canAttach = !window.TelexEditor

  let node = $state(opened)
  let dialog = $state()
  let host = $state()
  let editor = null
  let editorReady = $state(false)
  let live = null
  let lib = null
  let error = $state('')
  let loading = $state(true)
  let status = $state({ online: true })
  let ask = $state(null) // 'close' or { conflict: text }
  let previewHtml = $state('')
  let options = $state(readOptions())
  let info = $state({ line: 1, column: 1, selected: 0, undo: false, redo: false })
  let words = $state({ words: 0, chars: 0 })
  let headings = $state([])
  let uploading = $state(0)
  let versionText = $state('')
  let menu = $state(false)

  const isMarkdown = $derived(/\.(md|markdown|mdx)$/i.test(node.name))
  const mode = $derived(isMarkdown ? options.mode : 'source')
  const preview = $derived(mode === 'split' || mode === 'read')
  const outline = $derived(isMarkdown && options.outline && headings.length > 0)

  const modes = [
    ['live', 'Live', 'Formatierung direkt beim Schreiben'],
    ['source', 'Quelltext', 'Markdown im Rohtext'],
    ['split', 'Geteilt', 'Quelltext und Vorschau nebeneinander'],
    ['read', 'Lesen', 'Nur die fertige Ansicht'],
  ]

  function readOptions() {
    const defaults = { mode: 'live', wrap: true, spell: true, outline: false, font: 14 }
    try {
      const saved = JSON.parse(localStorage.getItem(OPTIONS_KEY) ?? '{}')
      return { ...defaults, ...saved, mode: modes.some(([m]) => m === saved.mode) ? saved.mode : 'live' }
    } catch {
      return defaults
    }
  }

  function setOption(patch) {
    Object.assign(options, patch)
    editor?.set({ live: mode === 'live', wrap: options.wrap, spell: options.spell })
    if (preview) renderPreview()
    try {
      localStorage.setItem(OPTIONS_KEY, JSON.stringify(options))
    } catch {}
  }

  // How this device shows up at the others' cursors.
  function deviceName() {
    const fromApp = new URLSearchParams(location.search).get('device')
    if (fromApp) return fromApp.slice(0, 30)
    const ua = navigator.userAgent
    const os = /Android/.test(ua) ? 'Android' : /iPhone|iPad/.test(ua) ? 'iPhone' : /Windows/.test(ua) ? 'Windows' : /Mac/.test(ua) ? 'Mac' : /Linux/.test(ua) ? 'Linux' : ''
    if (isApp) return 'Handy'
    return os ? `Browser (${os})` : 'Browser'
  }

  // Runs once: load reads node, and a new version must not reload the editor.
  $effect(() => {
    if (!standalone) dialog.showModal()
    untrack(load)
    const leave = (e) => {
      if (live?.pending) e.preventDefault()
    }
    const gone = () => live?.leave()
    // Mobile browsers keep a page in memory after pagehide; the session it left
    // is over, so it opens anew. Unsent typing comes back from local storage.
    const back = (e) => {
      if (e.persisted) location.reload()
    }
    addEventListener('beforeunload', leave)
    addEventListener('pagehide', gone)
    addEventListener('pageshow', back)
    return () => {
      removeEventListener('beforeunload', leave)
      removeEventListener('pagehide', gone)
      removeEventListener('pageshow', back)
      clearTimeout(countTimer)
      live?.leave()
      editor?.destroy()
    }
  })

  async function load() {
    if (node.size > OPEN_LIMIT) {
      error = `Die Datei ist ${formatSize(node.size)} groß. Der Editor öffnet Dateien bis 5 MB.`
      loading = false
      return
    }
    try {
      lib = await import('./codemirror.js')
      live = await lib.joinLive(node.id, {
        name: deviceName(),
        onstatus: (s) => {
          status = s
          if (s.node && s.node.id !== node.id) {
            node = s.node
            onsaved?.(node)
          }
        },
        onconflict: (text) => (ask = { conflict: text }),
      })
      editor = lib.createEditor(host, {
        live,
        name: node.name,
        folder: node.parentId,
        onlink: openLink,
        options: { live: mode === 'live', wrap: options.wrap, spell: options.spell },
        onchange: () => {
          clearTimeout(countTimer)
          countTimer = setTimeout(count, 250)
        },
        onstate: () => (info = editor?.info() ?? info),
        onsave: () => live.flush(),
        onfiles: insertFiles,
      })
      editorReady = true
      info = editor.info()
      count()
      editor.focus()
    } catch (err) {
      error = err.status === 423 ? 'Der Tresor ist gesperrt. Entsperre ihn und öffne die Datei dann noch einmal.' : err.message
    }
    loading = false
  }

  // Counting, the outline and the preview wait for a pause in the typing.
  let countTimer = 0
  function count() {
    const text = editor.text()
    words = { words: text.match(/[\p{L}\p{N}]+(?:[-'’][\p{L}\p{N}]+)*/gu)?.length ?? 0, chars: text.length }
    if (isMarkdown) headings = lib.headingsOf(editor.view.state.doc)
    if (preview) renderPreview()
  }

  // Pictures and files go into the note's folder, the note gets a link to them.
  async function insertFiles(files, pos) {
    if (pos !== undefined) editor.view.dispatch({ selection: { anchor: pos } })
    for (const file of files) {
      uploading++
      error = ''
      try {
        const picture = file.type.startsWith('image/')
        const pasted = picture && /^image\.\w+$/.test(file.name)
        const stamp = new Date().toLocaleString('sv-SE').replaceAll(':', '.')
        const stored = await uploadSmall(node.parentId, file, pasted ? `Bild ${stamp}.${file.name.split('.').pop()}` : file.name.replace(/[\[\]|#^]/g, '_'))
        lib.forgetNotes()
        if (!editor) return
        const { view } = editor
        const { from, to } = view.state.selection.main
        const insert = `${picture ? '!' : ''}[[${stored.name}]]\n`
        view.dispatch({ changes: { from, to, insert }, selection: { anchor: from + insert.length }, scrollIntoView: true, userEvent: 'input.paste' })
        onsaved?.(node)
      } catch (err) {
        error = `„${file.name}“ wurde nicht eingefügt: ${err.message}`
      } finally {
        uploading--
      }
    }
  }

  async function recreate() {
    try {
      await live.recreate()
      error = ''
    } catch (err) {
      error = err.message
    }
  }

  async function showVersions() {
    menu = false
    await live.flush()
    versionText = editor.text()
    ask = 'versions'
  }

  // A note about changes from outside disappears by itself.
  let notice = $state('')
  let noticeSeen = 0
  $effect(() => {
    const { notice: text, noticeAt } = status
    if (!text || noticeAt === noticeSeen) return
    const first = noticeSeen === 0 && Date.now() / 1000 - noticeAt > 30
    noticeSeen = noticeAt
    if (first) return
    notice = text
    const timer = setTimeout(() => (notice = ''), 12000)
    return () => clearTimeout(timer)
  })

  function goTo(h) {
    if (mode === 'read') article?.querySelectorAll('h1, h2, h3, h4, h5, h6')[headings.indexOf(h)]?.scrollIntoView()
    else editor.goTo(h.line)
    if (matchMedia('(max-width: 700px)').matches) setOption({ outline: false })
  }

  function renderPreview() {
    if (lib && editor) previewHtml = lib.renderMarkdown(editor.text())
  }

  // Embedded images find their files once the preview shows them.
  let article = $state()
  $effect(() => {
    previewHtml
    if (!article || !lib) return
    for (const img of article.querySelectorAll('img.embed[data-note]:not([src])')) {
      lib.resolveNote(img.dataset.note, node.parentId).then((n) => {
        if (n) img.src = `/api/nodes/${n.id}/content?inline=1&v=${n.size}-${n.mtime}`
        else img.replaceWith(Object.assign(document.createElement('span'), { className: 'missing', textContent: `„${img.dataset.note}“ nicht gefunden` }))
      })
    }
  })

  // Opens the note a [[link]] points to; one that does not exist yet can be created.
  async function openLink(target) {
    const found = await lib.resolveNote(target, node.parentId)
    if (found) {
      await leaveFor(found)
      return
    }
    ask = { create: target.split('/').pop().trim() }
  }

  async function leaveFor(next) {
    if (live?.pending) await live.flush()
    onopen?.(next)
  }

  async function createNote(name) {
    ask = null
    const file = /\.\w+$/.test(name) ? name : name + '.md'
    try {
      const res = await fetch(`/api/nodes/${node.parentId}/textfile`, {
        method: 'POST',
        headers: { 'X-Telex': '1', 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: file }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data?.error ?? `Fehler ${res.status}`)
      await leaveFor(data)
    } catch (err) {
      error = err.message
    }
  }

  function previewClick(e) {
    const box = e.target.closest('input.task-box')
    if (box) {
      e.preventDefault()
      lib.toggleTask(editor.view, Number(box.dataset.line))
      return
    }
    const link = e.target.closest('a.wikilink')
    if (link) {
      e.preventDefault()
      if (link.dataset.note) openLink(link.dataset.note)
    }
  }

  export async function close() {
    if (live?.pending) {
      await live.flush()
      if (live.pending) {
        ask = 'close'
        return
      }
    }
    onclose()
  }

  // Pressing Escape twice closes the dialog past oncancel. While the editor still
  // waits for the server or for an answer, it has to stay on screen.
  function forcedClose(e) {
    if (e.target === dialog && dialog?.isConnected) dialog.showModal()
  }

  const time = (unix) => new Date(unix * 1000).toLocaleTimeString('de-DE', { hour: '2-digit', minute: '2-digit' })

  const statusText = $derived(
    loading
      ? 'Wird geladen …'
      : !status.online
        ? 'Offline · Änderungen werden nachgereicht'
        : status.pending
          ? 'Wird gespeichert …'
          : status.savedAt
            ? `Gespeichert ${time(status.savedAt)}`
            : formatSize(node.size),
  )
  const langName = $derived((editorReady && lib.languageOf(node.name)?.name) || 'Text')
  const peers = $derived(status.peers ?? [])
</script>

<svelte:window
  onclick={(e) => { if (menu && !e.target.closest?.('.more')) menu = false }}
  onkeydown={(e) => { if (menu && e.key === 'Escape') { menu = false; e.preventDefault() } }}
/>

{#snippet body()}
  <header>
    <button class="icon" aria-label="Schließen" title="Schließen" onclick={close}><Icon name="close" size={16} /></button>
    <div class="title">
      <h2>{node.name}</h2>
      <span class:warn={!status.online || status.problem}>{statusText}</span>
    </div>
    {#if peers.length}
      <span class="peers" title={`Bearbeitet gerade auch: ${peers.map((p) => p.name || 'Gerät').join(', ')}`}>
        <span class="dot"></span>{peers.length === 1 ? peers[0].name || '1 Gerät' : `${peers.length} Geräte`}
      </span>
    {/if}
    {#if isMarkdown}
      <select class="mode" aria-label="Ansicht" title={modes.find(([m]) => m === mode)?.[2]} value={mode} onchange={(e) => setOption({ mode: e.target.value })}>
        {#each modes as [value, label]}<option {value}>{label}</option>{/each}
      </select>
    {/if}
    <span class="wide-only">
      <button class="icon" aria-label="Rückgängig" title="Rückgängig" disabled={!info.undo} onmousedown={(e) => e.preventDefault()} onclick={() => editor.undo()}><Icon name="undo" /></button>
      <button class="icon" aria-label="Wiederholen" title="Wiederholen" disabled={!info.redo} onmousedown={(e) => e.preventDefault()} onclick={() => editor.redo()}><Icon name="redo" /></button>
    </span>
    <button class="icon" aria-label="Suchen und ersetzen" title="Suchen und ersetzen (Strg+F)" disabled={loading || !editorReady || mode === 'read'} onclick={() => editor.search()}><Icon name="search" /></button>
    <div class="more">
      <button class="icon" aria-label="Weitere Funktionen" aria-haspopup="menu" aria-expanded={menu} title="Weitere Funktionen" disabled={!editorReady} onclick={() => (menu = !menu)}><Icon name="dots" /></button>
      {#if menu}
        <div class="menu" role="menu">
          <button class="narrow-only" role="menuitem" disabled={!info.undo} onclick={() => editor.undo()}><Icon name="undo" />Rückgängig</button>
          <button class="narrow-only" role="menuitem" disabled={!info.redo} onclick={() => editor.redo()}><Icon name="redo" />Wiederholen</button>
          {#if isMarkdown}
            <button role="menuitemcheckbox" aria-checked={options.outline} onclick={() => { menu = false; setOption({ outline: !options.outline }) }}><Icon name="outline" />Gliederung{#if options.outline}<Icon name="check" size={16} />{/if}</button>
          {/if}
          <button role="menuitemcheckbox" aria-checked={options.wrap} disabled={mode === 'live'} onclick={() => setOption({ wrap: !options.wrap })}><Icon name="wrap" />Zeilen umbrechen{#if options.wrap || mode === 'live'}<Icon name="check" size={16} />{/if}</button>
          <button role="menuitemcheckbox" aria-checked={options.spell} onclick={() => setOption({ spell: !options.spell })}><Icon name="note" />Rechtschreibprüfung{#if options.spell}<Icon name="check" size={16} />{/if}</button>
          {#if !fontParam}
            <div class="font">Schriftgröße
              <button aria-label="Kleiner" disabled={options.font <= 11} onclick={() => setOption({ font: options.font - 1 })}>−</button>
              <output>{options.font}</output>
              <button aria-label="Größer" disabled={options.font >= 26} onclick={() => setOption({ font: options.font + 1 })}>+</button>
            </div>
          {/if}
          <hr />
          <button role="menuitem" onclick={showVersions}><Icon name="history" />Ältere Versionen</button>
          <a role="menuitem" href={`/api/nodes/${node.id}/content`} download={node.name} onclick={() => (menu = false)}><Icon name="download" />Herunterladen</a>
        </div>
      {/if}
    </div>
  </header>
  {#if error || status.problem}<p class="err" role="alert">
      <span>{error || status.problem}</span>
      {#if status.gone && !error}<button class="secondary" onclick={recreate}>Datei neu anlegen</button>{/if}
    </p>{/if}
  {#if notice}<p class="notice" role="status">
      <span>{notice}</span>
      <button class="icon" aria-label="Hinweis schließen" onclick={() => (notice = '')}><Icon name="close" size={14} /></button>
    </p>{/if}
  {#if isMarkdown && editorReady && mode !== 'read'}
    <EditorTools run={(command) => editor.run(command)} onimage={(files) => insertFiles(files)} {canAttach} />
  {/if}
  <div class="panes" class:split={mode === 'split'} style:--editor-font={fontParam ? null : `${options.font}px`}>
    {#if outline}
      <nav aria-label="Gliederung">
        {#each headings as h}
          <button style:padding-left={`${(h.level - 1) * 12 + 10}px`} title={h.text} onclick={() => goTo(h)}>{h.text}</button>
        {/each}
      </nav>
    {/if}
    <div class="code" bind:this={host} class:hidden={loading || mode === 'read'}></div>
    {#if loading}<p class="hint">Wird geladen …</p>{/if}
    {#if preview}
      <!-- markdown-it runs with html: false, so this holds no markup from the file. -->
      <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions -->
      <article class="md" bind:this={article} onclick={previewClick}>{@html previewHtml}</article>
    {/if}
  </div>
  {#if editorReady}
    <footer>
      {#if uploading}<span>Wird hochgeladen …</span>{/if}
      {#if mode !== 'read'}<span>Zeile {info.line}, Spalte {info.column}</span>{/if}
      {#if info.selected}<span>{info.selected} markiert</span>{/if}
      <span>{words.words.toLocaleString('de-DE')} Wörter</span>
      <span class="chars">{words.chars.toLocaleString('de-DE')} Zeichen</span>
      <span class="lang">{langName}</span>
    </footer>
  {/if}
{/snippet}

{#if standalone}
  <!-- The app asks for its larger type with ?font=. -->
  <div class="editor standalone" style:--editor-font={fontParam ? `${fontParam}px` : null}>{@render body()}</div>
{:else}
  <dialog bind:this={dialog} class="editor" aria-label={`${node.name} bearbeiten`} oncancel={(e) => { e.preventDefault(); close() }} onclose={forcedClose}>
    {@render body()}
  </dialog>
{/if}

{#if ask === 'close'}
  <Dialog title="Noch nicht übertragen" onclose={() => (ask = null)}>
    <p>Die letzten Änderungen an „{node.name}“ sind noch nicht beim Server. Bleibt der Editor offen, werden sie übertragen, sobald die Verbindung wieder steht.</p>
    <div class="actions">
      <button class="primary" onclick={() => (ask = null)}>Offen lassen</button>
      <button class="secondary" onclick={() => { ask = null; onclose() }}>Trotzdem schließen</button>
    </div>
  </Dialog>
{:else if ask === 'versions'}
  <EditorHistory {node} text={versionText} {lib} onclose={() => (ask = null)} />
{:else if ask?.create}
  <Dialog title="Notiz anlegen?" onclose={() => (ask = null)}>
    <p>„{ask.create}“ gibt es noch nicht. Soll die Notiz im selben Ordner angelegt werden?</p>
    <div class="actions">
      <button class="primary" onclick={() => createNote(ask.create)}>Anlegen und öffnen</button>
      <button class="secondary" onclick={() => (ask = null)}>Abbrechen</button>
    </div>
  </Dialog>
{:else if ask?.conflict !== undefined}
  <Dialog title="Datei wurde inzwischen geändert" onclose={() => (ask = null)}>
    <p>Während die Verbindung weg war, hat sich „{node.name}“ auf dem Server geändert. Der Editor zeigt jetzt die Fassung des Servers.</p>
    <p>Übernimmst du deine Fassung, ersetzt sie den Text für alle.</p>
    <div class="actions">
      <button class="primary" onclick={() => { live.replaceWith(ask.conflict); ask = null }}>Meine Fassung übernehmen</button>
      <button class="secondary" onclick={() => (ask = null)}>Server-Fassung behalten</button>
    </div>
  </Dialog>
{/if}

<style>
  dialog.editor {
    width: 100vw;
    height: 100vh;
    height: 100dvh;
    max-width: none;
    max-height: none;
    margin: 0;
    padding: 0;
    border: 0;
    background: var(--surface);
    color: var(--text);
  }
  dialog.editor[open],
  .standalone {
    display: flex;
    flex-direction: column;
  }
  .standalone {
    position: fixed;
    inset: 0;
    background: var(--surface);
    color: var(--text);
  }
  .peers {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 0 10px;
    height: 28px;
    border-radius: 14px;
    background: var(--hover);
    font-size: 13px;
    white-space: nowrap;
  }
  .dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: #2f9e62;
  }
  header {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 9px 12px;
    border-bottom: 1px solid var(--line-strong);
    background: var(--surface);
    flex: none;
  }
  .title {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    padding: 0 6px;
  }
  h2 {
    margin: 0;
    font-size: 15px;
    font-weight: 600;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .title span {
    font-size: 12px;
    color: var(--muted);
  }
  .title span.warn {
    color: var(--warning-text);
  }
  .mode {
    width: 122px;
    flex: none;
    font-weight: 600;
  }
  .wide-only {
    display: inline-flex;
  }
  .menu .narrow-only {
    display: none;
  }
  .more {
    position: relative;
    flex: none;
  }
  .menu {
    position: absolute;
    top: calc(100% + 6px);
    right: 0;
    z-index: 20;
    width: 270px;
    padding: 6px;
    border: 1px solid var(--line-strong);
    border-radius: var(--radius);
    background: var(--surface);
    box-shadow: var(--shadow-lg);
  }
  .menu > button,
  .menu > a,
  .font {
    display: flex;
    align-items: center;
    gap: 10px;
    width: 100%;
    min-height: var(--control);
    padding: 0 10px;
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    color: inherit;
    text-align: left;
    text-decoration: none;
    cursor: pointer;
  }
  .menu > button :global(svg:nth-of-type(2)) {
    margin-left: auto;
    color: var(--accent);
  }
  .menu > :is(button, a):hover:not(:disabled) {
    background: var(--hover);
  }
  .menu > button:disabled {
    opacity: 0.5;
    cursor: default;
  }
  .menu hr {
    margin: 6px 4px;
    border: 0;
    border-top: 1px solid var(--line);
  }
  .font {
    cursor: default;
  }
  .font button {
    width: 32px;
    height: 32px;
    border: 1px solid var(--control-line);
    border-radius: var(--radius-s);
    background: var(--surface);
    cursor: pointer;
  }
  .font button:first-of-type {
    margin-left: auto;
  }
  .notice,
  .err {
    display: flex;
    align-items: center;
    gap: 12px;
  }
  .notice {
    margin: 0;
    padding: 4px 8px 4px 14px;
    background: var(--accent-soft);
    flex: none;
  }
  .notice span,
  .err span {
    flex: 1;
  }
  nav {
    flex: none;
    width: 230px;
    padding: 10px 6px;
    overflow: auto;
    border-right: 1px solid var(--line);
    background: var(--surface-2);
  }
  nav button {
    display: block;
    width: 100%;
    padding: 6px 10px;
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    text-align: left;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    cursor: pointer;
  }
  nav button:hover {
    background: var(--hover);
  }
  footer {
    display: flex;
    gap: 18px;
    padding: 4px 14px;
    border-top: 1px solid var(--line);
    background: var(--surface-2);
    color: var(--muted);
    font-size: 12px;
    white-space: nowrap;
    overflow: hidden;
    flex: none;
  }
  .lang {
    margin-left: auto;
  }
  .err {
    margin: 0;
    padding: 8px 14px;
    background: color-mix(in srgb, var(--danger) 12%, transparent);
    color: var(--danger);
  }
  .panes {
    flex: 1;
    min-height: 0;
    display: flex;
  }
  .code {
    flex: 1;
    min-width: 0;
    height: 100%;
  }
  .code.hidden {
    display: none;
  }
  .hint {
    margin: 20px;
    color: var(--muted);
  }
  .md {
    flex: 1;
    min-width: 0;
    overflow: auto;
    padding: 16px 24px;
    border-left: 1px solid var(--line);
    background: var(--surface);
    font-size: calc(var(--editor-font, 14px) + 1px);
    line-height: 1.6;
    overflow-wrap: anywhere;
  }
  .md :global(pre),
  .md :global(code) {
    font-family: Consolas, 'Cascadia Mono', monospace;
    background: var(--hover);
    border-radius: 4px;
  }
  .md :global(pre) {
    padding: 10px;
    overflow: auto;
  }
  .md :global(table) {
    border-collapse: collapse;
  }
  .md :global(th),
  .md :global(td) {
    border: 1px solid var(--line);
    padding: 4px 8px;
  }
  .md :global(img) {
    max-width: 100%;
  }
  .md :global(mark) {
    background: color-mix(in srgb, #ffd43b 45%, transparent);
    color: inherit;
    border-radius: 3px;
  }
  .md :global(li.task) {
    list-style: none;
    margin-left: -1.4em;
  }
  .md :global(li.task.done) {
    color: var(--muted);
    text-decoration: line-through;
  }
  .md :global(.task-box) {
    width: 16px;
    height: 16px;
    margin: 0 4px 0 0;
    vertical-align: -2px;
    cursor: pointer;
    accent-color: var(--accent);
  }
  .md :global(a.wikilink) {
    color: var(--accent);
  }
  .md :global(.tag) {
    padding: 0 5px;
    border-radius: 4px;
    background: color-mix(in srgb, var(--accent) 14%, transparent);
    color: var(--accent);
    font-size: 0.92em;
  }
  .md :global(table.props) {
    margin-bottom: 16px;
    font-size: 0.92em;
  }
  .md :global(table.props th) {
    text-align: left;
    color: var(--muted);
    font-weight: 500;
  }
  .md :global(.callout) {
    margin: 12px 0;
    padding: 8px 14px;
    border-left: 4px solid var(--accent);
    border-radius: 4px;
    background: color-mix(in srgb, var(--accent) 8%, transparent);
  }
  .md :global(.callout-warning),
  .md :global(.callout-caution) {
    border-color: #e67700;
    background: color-mix(in srgb, #e67700 10%, transparent);
  }
  .md :global(.callout-danger),
  .md :global(.callout-error) {
    border-color: var(--danger);
    background: color-mix(in srgb, var(--danger) 10%, transparent);
  }
  .md :global(.callout-tip),
  .md :global(.callout-success) {
    border-color: #2f9e44;
    background: color-mix(in srgb, #2f9e44 10%, transparent);
  }
  .md :global(.callout-title) {
    font-weight: 600;
    margin-bottom: 4px;
  }
  .md :global(.missing) {
    color: var(--muted);
    font-style: italic;
  }
  .actions {
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: 8px;
    margin-top: 20px;
  }
  @media (max-width: 700px) {
    .wide-only {
      display: none;
    }
    .menu .narrow-only {
      display: flex;
    }
    .mode {
      width: 108px;
      padding: 0 24px 0 10px;
    }
    nav {
      position: absolute;
      inset: 0 0 0 auto;
      z-index: 10;
      width: min(300px, 85%);
      border-left: 1px solid var(--line-strong);
      box-shadow: var(--shadow-lg);
    }
    .panes {
      position: relative;
    }
    .chars {
      display: none;
    }
    .peers {
      max-width: 110px;
      overflow: hidden;
      text-overflow: ellipsis;
    }
    .panes.split .code {
      display: none;
    }
    .md {
      border-left: 0;
    }
    dialog.editor {
      --editor-font: 16px;
    }
  }
</style>
