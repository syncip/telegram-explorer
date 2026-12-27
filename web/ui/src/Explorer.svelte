<script>
  import { tick, untrack } from 'svelte'
  import { api, compareNames, editable, EDIT_LIMIT, formatDate, formatSize, kindOf, post, ROOT, stateLabel, typeLabel } from './api.js'
  import { addDropped, addFolderInput, cancel as cancelUpload, enqueue, resume, retry as retryUpload, syncJobs, uploads } from './uploads.svelte.js'
  import Dialog from './Dialog.svelte'
  import FileIcon from './FileIcon.svelte'
  import { live, on } from './live.js'
  import Icon from './Icon.svelte'
  import Logs from './Logs.svelte'
  import Preview from './Preview.svelte'
  import Editor from './Editor.svelte'
  import Properties from './Properties.svelte'
  import Settings from './Settings.svelte'
  import ShareDialog from './ShareDialog.svelte'
  import Shares from './Shares.svelte'
  import SpeedControl from './SpeedControl.svelte'
  import TreeNode from './TreeNode.svelte'
  import UploadPanel from './UploadPanel.svelte'
  import { isApp, onBack, onMessage, send } from './native.js'

  let { app, onlogout } = $props()

  const COLUMNS = [
    { key: 'mtime', label: 'Änderungsdatum', width: 150, value: (n) => (mode === 'trash' ? n.trashedAt : n.mtime), text: (n) => formatDate(mode === 'trash' ? n.trashedAt : n.mtime) },
    { key: 'ctime', label: 'Erstellt', width: 150, value: (n) => n.ctime, text: (n) => formatDate(n.ctime) },
    { key: 'type', label: 'Typ', width: 125, value: typeLabel, text: typeLabel },
    { key: 'size', label: 'Größe', width: 95, right: true, value: (n) => n.size, text: (n) => formatSize(n.size) },
    { key: 'enc', label: 'Verschlüsselung', width: 130, value: (n) => (n.isDir ? '' : n.encrypted ? 'a' : 'b'), text: (n) => (n.isDir ? '' : n.encrypted ? 'Verschlüsselt' : 'Unverschlüsselt') },
    { key: 'share', label: 'Freigabe', width: 90, value: (n) => (n.shared ? 0 : 1), text: (n) => (n.shared ? 'Geteilt' : '') },
    { key: 'state', label: 'Zustand', width: 180, value: stateLabel, text: stateLabel },
    { key: 'files', label: 'Dateien', width: 80, right: true, value: (n) => n.fileCount ?? 0, text: (n) => (n.isDir ? String(n.fileCount ?? 0) : '') },
    { key: 'segments', label: 'Segmente', width: 90, right: true, value: (n) => n.segments, text: (n) => String(n.segments) },
    { key: 'md5', label: 'MD5', width: 290, mono: true, value: (n) => n.md5 ?? '', text: (n) => n.md5 ?? '' },
    { key: 'sha256', label: 'SHA-256', width: 470, mono: true, value: (n) => n.sha256 ?? '', text: (n) => n.sha256 ?? '' },
  ]
  const DEFAULT_COLUMNS = ['mtime', 'type', 'size', 'enc', 'state']
  const NAME_WIDTH = 220

  function readColumns() {
    try {
      const saved = JSON.parse(localStorage.getItem('telex-columns'))
      if (Array.isArray(saved?.visible)) return { visible: saved.visible, widths: saved.widths ?? {} }
    } catch {}
    return { visible: DEFAULT_COLUMNS, widths: {} }
  }

  const columnLabel = (col) => (col.key === 'mtime' && mode === 'trash' ? 'Gelöscht am' : col.label)

  let columnPrefs = $state(readColumns())
  let windowWidth = $state(innerWidth)
  let verify = $state(null)
  let stats = $state(null)

  function saveColumns() {
    try {
      localStorage.setItem('telex-columns', JSON.stringify(columnPrefs))
    } catch {}
  }

  function toggleColumn(key) {
    const on = columnPrefs.visible.includes(key)
    columnPrefs.visible = on ? columnPrefs.visible.filter((k) => k !== key) : COLUMNS.map((c) => c.key).filter((k) => k === key || columnPrefs.visible.includes(k))
    saveColumns()
  }

  const widthOf = (col) => columnPrefs.widths[col.key] ?? col.width
  const shownColumns = $derived(windowWidth < 760 ? COLUMNS.filter((c) => c.key === 'size') : COLUMNS.filter((c) => columnPrefs.visible.includes(c.key)))
  const tableWidth = $derived(shownColumns.reduce((sum, c) => sum + widthOf(c), NAME_WIDTH))

  function startResize(e, col) {
    e.preventDefault()
    e.stopPropagation()
    const startX = e.clientX
    const startWidth = widthOf(col)
    const move = (ev) => (columnPrefs.widths[col.key] = Math.max(50, startWidth + ev.clientX - startX))
    const up = () => {
      removeEventListener('pointermove', move)
      removeEventListener('pointerup', up)
      saveColumns()
    }
    addEventListener('pointermove', move)
    addEventListener('pointerup', up)
  }

  function showColumnMenu(e) {
    const entries = COLUMNS.map((c) => ({ label: columnLabel(c), checked: () => columnPrefs.visible.includes(c.key), action: () => toggleColumn(c.key) }))
    openMenu(e, entries, { title: 'Spalten', keep: true, id: 'columns' })
  }

  let mode = $state('files') // files | search | trash | shares | logs
  let currentId = $state(ROOT)
  let path = $state([])
  let items = $state([])
  let unfinished = $state([])
  let resumeTarget = null
  let selected = $state(new Set())
  let anchor = $state(null)
  let back = $state([])
  let forward = $state([])
  let view = $state(readView())
  let sort = $state({ key: 'name', dir: 1 })
  let query = $state('')
  let encrypt = $state(true)
  let clipboard = $state([])
  let treeVersion = $state(0)
  let menu = $state(null)
  let modal = $state(null)
  let conflict = $state(null) // apart from modal, an upload waits for the answer
  let editing = $state(null) // the file open in the text editor
  let editor = $state()
  let error = $state('')
  let dragging = $state(false)
  let navOpen = $state(false)
  let loaded = $state(false)
  let jobs = $state([])
  let fileInput = $state()
  let resumeInput = $state()
  let folderInput = $state()
  let rootNode = $state(null)

  function readView() {
    try {
      return localStorage.getItem('telex-view') === 'icons' ? 'icons' : 'details'
    } catch {
      return 'details'
    }
  }

  function setView(v) {
    view = v
    try {
      localStorage.setItem('telex-view', v)
    } catch {}
  }

  const sorted = $derived.by(() => {
    const value = COLUMNS.find((c) => c.key === sort.key)?.value ?? ((n) => n.name)
    return [...items].sort((a, b) => {
      if (a.isDir !== b.isDir) return a.isDir ? -1 : 1
      const [x, y] = [value(a), value(b)]
      const order = typeof x === 'string' && typeof y === 'string' ? compareNames(x, y) : x < y ? -1 : x > y ? 1 : 0
      return order * sort.dir || compareNames(a.name, b.name)
    })
  })

  // Unfinished uploads: the ones running here, and the ones only the server
  // still knows about, for example after the browser was closed.
  const unfinishedRows = $derived.by(() => {
    if (mode !== 'files') return []
    const local = uploads.items.filter((i) => i.parentId === currentId && ['queued', 'running', 'error'].includes(i.state))
    const ids = new Set(local.map((i) => i.id))
    return [
      ...local.map((item) => ({ key: `local-${item.key}`, name: item.name, size: item.file.size, received: item.sent, encrypted: item.encrypted, item })),
      ...unfinished.filter((u) => u.parentId === currentId && !ids.has(u.id)).map((upload) => ({ ...upload, key: upload.id, upload })),
    ]
  })

  const selection = $derived(sorted.filter((n) => selected.has(n.id)))
  const single = $derived(selection.length === 1 ? selection[0] : null)
  const canEdit = $derived(mode === 'files' || mode === 'search')
  // With previews in the list all rows get taller, so that the names stay in line.
  const hasThumbs = $derived(items.some((n) => n.thumb))
  const totalSize = $derived(selection.reduce((sum, n) => sum + n.size, 0))

  async function guard(fn) {
    try {
      error = ''
      return await fn()
    } catch (err) {
      error = err.message
    }
  }

  // Only the newest load counts, an older answer may arrive after it. Loads also
  // run in the background, so they leave messages of the user's own actions alone.
  let loads = 0
  let searchTimer
  let loadFailed = false
  async function load() {
    const run = ++loads
    try {
      if (mode === 'trash' || mode === 'search') {
        const list = await api(mode === 'trash' ? '/trash' : '/search?q=' + encodeURIComponent(query))
        if (run !== loads) return
        items = list
      } else if (mode === 'files') {
        const [info, list, open] = await Promise.all([api(`/nodes/${currentId}`), api(`/nodes/${currentId}/children`), api(`/nodes/${currentId}/uploads`)])
        if (run !== loads) return
        path = info.path
        items = list
        unfinished = open
        encrypt = info.encryptDefault
        if (currentId === ROOT) rootNode = info.node
      }
      if (loadFailed) error = ''
      loadFailed = false
    } catch (err) {
      if (run !== loads) return
      // The folder is gone, so what it held must not stay on screen.
      if (err.status === 404) items = unfinished = []
      error = err.message
      loadFailed = true
    }
    loaded = true
    const alive = new Set(items.map((n) => n.id))
    selected = new Set([...selected].filter((id) => alive.has(id)))
  }

  // The tree needs its root even when the page opens on the shares or the log.
  async function loadRoot() {
    try {
      rootNode = (await api(`/nodes/${ROOT}`)).node
    } catch {}
  }

  function leaveView() {
    clearTimeout(searchTimer)
    query = ''
    error = ''
    selected = new Set()
    anchor = null
    navOpen = false
  }

  function go(id, remember = true) {
    if (remember && id !== currentId) {
      back = [...back, currentId]
      forward = []
    }
    // Entries of another view must not show up as the content of this folder.
    if (mode !== 'files') {
      items = []
      loaded = false
    }
    currentId = id
    mode = 'files'
    leaveView()
    return load()
  }

  // Opens the folder of a shared file and marks the file there.
  async function reveal({ folderId, nodeId }) {
    const done = go(folderId)
    selected = new Set([nodeId])
    anchor = nodeId
    await done
    await tick()
    document.getElementById(`item-${nodeId}`)?.scrollIntoView({ block: 'center' })
  }

  function goBack() {
    if (mode !== 'files') {
      go(currentId, false)
      return
    }
    const id = back.at(-1)
    back = back.slice(0, -1)
    forward = [...forward, currentId]
    go(id, false)
  }

  function goForward() {
    const id = forward.at(-1)
    forward = forward.slice(0, -1)
    back = [...back, currentId]
    go(id, false)
  }

  // The Android app's back button: close what is open, then walk back.
  $effect(() => onBack(handleBack))

  // Files shared to the Android app from other apps wait here until uploaded.
  let sharedCount = $state(0)
  $effect(() => {
    if (!isApp) return
    const off = onMessage((m) => {
      if (m.type === 'shared') sharedCount = m.count
    })
    send({ type: 'explorer' })
    return off
  })

  // The accept marker tells the app which files the picker is for; a bridge message
  // could arrive after the picker request.
  function uploadShared() {
    fileInput.accept = 'telex/shared'
    fileInput.click()
    fileInput.accept = ''
  }

  function answerConflict(choice) {
    conflict?.resolve(choice)
    conflict = null
  }

  function handleBack() {
    if (conflict) {
      answerConflict('skip')
      return true
    }
    if (editing) {
      editor?.close()
      return true
    }
    if (modal) {
      if (!modal.busy) modal = null
      return true
    }
    if (menu) {
      menu = null
      return true
    }
    if (navOpen) {
      navOpen = false
      return true
    }
    if (selected.size) {
      selected = new Set()
      return true
    }
    if (mode !== 'files') {
      go(currentId, false)
      return true
    }
    if (back.length) {
      goBack()
      return true
    }
    return false
  }

  function pickFolderClick() {
    if (isApp) folderInput.accept = 'telex/folder'
    folderInput.click()
  }

  function goUp() {
    if (path.length > 1) go(path.at(-2).id)
  }

  function setMode(next) {
    mode = next
    items = []
    unfinished = []
    loaded = false
    leaveView()
    load()
  }

  function onSearch() {
    clearTimeout(searchTimer)
    searchTimer = setTimeout(() => {
      if (query.trim()) {
        if (mode !== 'search') {
          mode = 'search'
          items = []
          loaded = false
        }
        selected = new Set()
        load()
      } else if (mode === 'search') {
        go(currentId, false)
      }
    }, 200)
  }

  function refreshAll() {
    treeVersion++
    loadRoot()
    return load()
  }

  function open(node) {
    if (mode === 'trash') return
    if (node.isDir) {
      go(node.id)
    } else if (editable(node) && node.size <= EDIT_LIMIT) {
      editing = node
    } else if (kindOf(node) === 'pdf') {
      window.open(`/api/nodes/${node.id}/content?inline=1`, '_blank', 'noopener')
    } else {
      modal = { type: 'preview', node }
    }
  }

  function clickItem(e, node) {
    menu = null
    if (e.pointerType === 'touch' && !e.ctrlKey && selected.size === 0) {
      open(node)
      return
    }
    const from = sorted.findIndex((n) => n.id === anchor)
    if (e.shiftKey && from >= 0) {
      const to = sorted.findIndex((n) => n.id === node.id)
      const [a, b] = from < to ? [from, to] : [to, from]
      selected = new Set(sorted.slice(a, b + 1).map((n) => n.id))
      return
    }
    if (e.ctrlKey || e.metaKey) {
      const next = new Set(selected)
      next.has(node.id) ? next.delete(node.id) : next.add(node.id)
      selected = next
    } else {
      selected = new Set([node.id])
    }
    anchor = node.id
  }

  function sortBy(key) {
    sort = { key, dir: sort.key === key ? -sort.dir : 1 }
  }

  function download(nodes = selection) {
    if (nodes.length === 0) return
    const a = document.createElement('a')
    a.href = nodes.length === 1 && !nodes[0].isDir
      ? `/api/nodes/${nodes[0].id}/content`
      : `/api/zip?ids=${nodes.map((n) => n.id).join(',')}`
    a.rel = 'noopener'
    a.click()
  }

  function ask(title, label, value, action) {
    modal = { type: 'prompt', title, label, value, action }
  }

  function newTextDocument(parent = currentId) {
    ask('Neues Textdokument', 'Name', 'Notiz.md', async (name) => {
      const node = await post(`/nodes/${parent}/textfile`, { name })
      await load()
      editing = node
    })
  }

  function newFolder(parent = currentId) {
    ask('Neuer Ordner', 'Name', 'Neuer Ordner', async (name) => {
      await post(`/nodes/${parent}/mkdir`, { name })
      await refreshAll()
    })
  }

  async function verifyNodes(ids, deep = false) {
    await guard(async () => {
      await post('/verify', { ids, deep })
      await poll()
    })
  }

  async function endShare(node) {
    await guard(async () => {
      await api(`/nodes/${node.id}/shares`, { method: 'DELETE' })
      await refreshAll()
    })
  }

  function rename(node = single) {
    if (!node) return
    ask('Umbenennen', 'Neuer Name', node.name, async (name) => {
      await api(`/nodes/${node.id}`, { method: 'PATCH', body: { name } })
      await refreshAll()
    })
  }

  async function remove(nodes = selection) {
    if (nodes.length === 0) return
    await guard(async () => {
      await post('/delete', { ids: nodes.map((n) => n.id) })
      await refreshAll()
    })
  }

  function cut() {
    clipboard = selection.map((n) => n.id)
  }

  async function moveTo(list, target) {
    const ids = list.filter((id) => id !== target)
    if (ids.length === 0) return
    await guard(async () => {
      await post('/move', { ids, target })
      clipboard = []
      await refreshAll()
    })
  }

  async function paste() {
    if (clipboard.length && mode === 'files') await moveTo(clipboard, currentId)
  }

  async function restore(nodes = selection) {
    await guard(async () => {
      await post('/trash/restore', { ids: nodes.map((n) => n.id) })
      await refreshAll()
    })
  }

  function purge(nodes = selection) {
    if (nodes.length === 0) return
    modal = {
      type: 'confirm',
      title: 'Endgültig löschen',
      ok: 'Löschen',
      danger: true,
      text: nodes.length === 1 ? `„${nodes[0].name}“ wird unwiderruflich gelöscht, auch bei Telegram.` : `${nodes.length} Einträge werden unwiderruflich gelöscht, auch bei Telegram.`,
      action: async () => {
        await post('/trash/purge', { ids: nodes.map((n) => n.id) })
        await refreshAll()
      },
    }
  }

  async function logout() {
    await guard(async () => {
      await post('/logout')
      onlogout()
    })
  }

  function lockVault() {
    modal = {
      type: 'confirm',
      title: 'Tresor sperren',
      text: 'Freigaben, SFTP, WebDAV und laufende Übertragungen halten an, bis die Passphrase wieder eingegeben wird.',
      ok: 'Sperren',
      action: async () => {
        await post('/lock')
        onlogout()
      },
    }
  }

  // One menu for right clicks and for the buttons of the toolbar, which it opens
  // below. Its real height is only known once it is there, see placeMenu.
  function openMenu(e, entries, options = {}) {
    e.preventDefault()
    e.stopPropagation()
    if (options.id && menu?.id === options.id) {
      menu = null
      return
    }
    if (entries.length === 0) {
      menu = null
      return
    }
    const button = e.type === 'click' ? e.currentTarget.getBoundingClientRect() : null
    menu = { x: button ? button.left : e.clientX, y: button ? button.bottom + 6 : e.clientY, focus: !!button && e.detail === 0, ...options, entries }
  }

  function placeMenu(el) {
    const { width, height } = el.getBoundingClientRect()
    el.style.left = `${Math.max(8, Math.min(menu.x, innerWidth - width - 8))}px`
    el.style.top = `${Math.max(8, Math.min(menu.y, innerHeight - height - 8))}px`
    if (menu.focus) el.querySelector('button')?.focus()
  }

  const uploadMenu = (e) =>
    openMenu(
      e,
      [
        { label: 'Dateien auswählen', icon: 'file', action: () => fileInput.click() },
        { label: 'Ordner auswählen', icon: 'folder', action: pickFolderClick },
      ],
      { id: 'upload' },
    )

  const checkEntries = (ids, what) => [
    { label: `${what} prüfen`, icon: 'shield', action: () => verifyNodes(ids()) },
    { label: 'Inhalt prüfen (lädt herunter)', icon: 'scan', action: () => verifyNodes(ids(), true) },
  ]

  const shareEntries = (node) => [
    { label: 'Teilen', icon: 'share', action: () => (modal = { type: 'share', node }) },
    ...(node.shared ? [{ label: 'Freigabe beenden', icon: 'unlink', action: () => endShare(node) }] : []),
  ]

  function showMenu(e, node) {
    if (node && !selected.has(node.id)) selected = new Set([node.id])
    const many = selected.size > 1
    const title = node ? (many ? `${selected.size} ausgewählt` : node.name) : ''
    const entries = []
    if (mode === 'trash') {
      if (node) {
        entries.push({ label: 'Wiederherstellen', icon: 'restore', action: () => restore() })
        entries.push({ sep: true })
        entries.push({ label: 'Endgültig löschen', icon: 'trash', danger: true, keys: 'Entf', action: () => purge() })
      }
    } else if (node) {
      const ids = () => selection.map((n) => n.id)
      if (!many) entries.push({ label: 'Öffnen', icon: node.isDir ? 'folder' : 'open', keys: 'Enter', action: () => open(node), bold: true })
      if (!many && editable(node)) entries.push({ label: 'Bearbeiten', icon: 'note', action: () => (editing = node) })
      entries.push({ label: many || node.isDir ? 'Als ZIP herunterladen' : 'Herunterladen', icon: 'download', action: () => download() })
      if (!many) entries.push(...shareEntries(node))
      entries.push({ sep: true })
      entries.push({ label: 'Ausschneiden', icon: 'cut', keys: 'Strg+X', action: cut })
      if (!many) entries.push({ label: 'Umbenennen', icon: 'rename', keys: 'F2', action: () => rename(node) })
      entries.push({ sep: true })
      entries.push(...checkEntries(ids, many ? 'Auswahl' : node.isDir ? 'Ordner' : 'Datei'))
      if (!many) entries.push({ label: 'Eigenschaften', icon: 'info', action: () => (modal = { type: 'props', node }) })
      entries.push({ sep: true })
      entries.push({ label: 'Löschen', icon: 'trash', danger: true, keys: 'Entf', action: () => remove() })
    } else if (mode === 'files') {
      entries.push({ label: 'Neuer Ordner', icon: 'folderPlus', action: () => newFolder() })
      entries.push({ label: 'Neues Textdokument', icon: 'note', action: () => newTextDocument() })
      entries.push({ label: 'Dateien hochladen', icon: 'upload', action: () => fileInput.click() })
      entries.push({ label: 'Ordner hochladen', icon: 'folder', action: pickFolderClick })
      if (clipboard.length) entries.push({ label: `Einfügen (${clipboard.length})`, icon: 'paste', keys: 'Strg+V', action: paste })
      entries.push({ sep: true })
      entries.push(...checkEntries(() => [currentId], 'Ordner'))
      entries.push({ sep: true })
      entries.push({ label: 'Aktualisieren', icon: 'refresh', keys: 'F5', action: refreshAll })
    }
    openMenu(e, entries, { title })
  }

  function treeMenu(e, node) {
    const root = node.id === ROOT
    const entries = [
      { label: 'Öffnen', icon: 'folder', bold: true, action: () => go(node.id) },
      { label: 'Neuer Ordner', icon: 'folderPlus', action: () => newFolder(node.id) },
      { label: 'Als ZIP herunterladen', icon: 'download', action: () => download([node]) },
      ...(root ? [] : shareEntries(node)),
      { sep: true },
      ...(root ? [] : [{ label: 'Umbenennen', icon: 'rename', action: () => rename(node) }]),
      ...checkEntries(() => [node.id], 'Ordner'),
      { label: 'Eigenschaften', icon: 'info', action: () => (modal = { type: 'props', node }) },
      ...(root ? [] : [{ sep: true }, { label: 'Löschen', icon: 'trash', danger: true, action: () => remove([node]) }]),
    ]
    openMenu(e, entries, { title: root ? 'Dieser Speicher' : node.name })
  }

  function navMenu(e) {
    openMenu(e, [
      { label: 'Neuer Ordner', icon: 'folderPlus', action: () => newFolder(ROOT) },
      { label: 'Aktualisieren', icon: 'refresh', action: refreshAll },
    ])
  }

  function menuKey(e) {
    if (e.key === 'Escape') {
      menu = null
    } else if (['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(e.key)) {
      e.preventDefault()
      const all = [...document.querySelectorAll('.menu button')]
      const at = all.indexOf(document.activeElement)
      const next = e.key === 'Home' ? 0 : e.key === 'End' ? -1 : e.key === 'ArrowDown' ? (at + 1) % all.length : at <= 0 ? -1 : at - 1
      all.at(next)?.focus()
    }
  }

  function onKey(e) {
    if (modal || conflict || editing || e.target.closest?.('input, select, textarea, dialog')) return
    if (menu) {
      menuKey(e)
      return
    }
    const listed = mode === 'files' || mode === 'search' || mode === 'trash'
    const ctrl = e.ctrlKey || e.metaKey
    if (e.key === 'Delete') {
      mode === 'trash' ? purge() : canEdit && remove()
    } else if (e.key === 'F2' && canEdit) {
      e.preventDefault()
      rename()
    } else if (e.key === 'Enter' && single) {
      // Enter on a button presses that button.
      if (!e.target.closest?.('button:not(.tile), a')) open(single)
    } else if (e.key === 'Backspace' && mode === 'files') {
      goUp()
    } else if (e.key === 'F5') {
      e.preventDefault()
      refreshAll()
    } else if (ctrl && e.key === 'a' && listed) {
      e.preventDefault()
      selected = new Set(items.map((n) => n.id))
    } else if (ctrl && e.key === 'x' && canEdit) {
      cut()
    } else if (ctrl && e.key === 'v') {
      paste()
    } else if (e.key === 'Escape') {
      selected = new Set()
      clipboard = []
    } else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      if (sorted.length === 0) return
      e.preventDefault()
      const at = sorted.findIndex((n) => n.id === anchor)
      const next = sorted[Math.max(0, Math.min(sorted.length - 1, at + (e.key === 'ArrowDown' ? 1 : -1)))]
      selected = new Set([next.id])
      anchor = next.id
      document.getElementById(`item-${next.id}`)?.scrollIntoView({ block: 'nearest' })
    }
  }

  function onDragStart(e, node) {
    const ids = selected.has(node.id) ? [...selected] : [node.id]
    e.dataTransfer.setData('application/x-telex-nodes', JSON.stringify(ids))
    e.dataTransfer.effectAllowed = 'move'
  }

  function hasFiles(e) {
    return [...e.dataTransfer.types].includes('Files')
  }

  // Next to the file list a dropped file would replace the page and stop uploads.
  function catchFiles(e) {
    if (e.defaultPrevented || !e.dataTransfer || !hasFiles(e) || e.target.closest?.('.cm-editor, input[type="file"]')) return
    e.preventDefault()
    e.dataTransfer.dropEffect = 'none'
  }

  async function onDrop(e) {
    dragging = false
    if (!hasFiles(e) || mode !== 'files') return
    e.preventDefault()
    await guard(() => addDropped(e.dataTransfer, currentId, encrypt))
    await refreshAll()
  }

  function dropOnFolder(e, node) {
    const raw = e.dataTransfer.getData('application/x-telex-nodes')
    if (!raw || !node.isDir) return
    e.preventDefault()
    e.stopPropagation()
    moveTo(JSON.parse(raw), node.id)
  }

  function pickFiles(e) {
    for (const f of e.target.files) enqueue(f, currentId, encrypt)
    e.target.value = ''
  }

  function pickResume(e) {
    const [file] = e.target.files
    e.target.value = ''
    if (!file) return
    try {
      error = ''
      resume(file, resumeTarget)
    } catch (err) {
      error = err.message
    }
  }

  function chooseResume(upload) {
    resumeTarget = upload
    resumeInput.click()
  }

  function discardUpload(row) {
    modal = {
      type: 'confirm',
      title: 'Upload verwerfen',
      text: `Der unfertige Upload „${row.name}“ wird abgebrochen, das schon Übertragene gelöscht.`,
      ok: 'Verwerfen',
      danger: true,
      action: async () => {
        if (row.item) await cancelUpload(row.item)
        else await api(`/uploads/${row.upload.id}`, { method: 'DELETE' })
        await load()
      },
    }
  }

  const rowState = (row) => {
    const part = `${formatSize(row.received)} von ${formatSize(row.size)}`
    const pct = row.size ? Math.floor((row.received / row.size) * 100) : 0
    if (!row.item) return `Unvollständig, ${pct} %, ${part}`
    if (row.item.state === 'queued') return `Wartet, ${part}`
    if (row.item.state === 'error') return `Fehlgeschlagen bei ${pct} %, ${part}`
    return `Wird hochgeladen, ${pct} %, ${part}`
  }

  async function pickFolder(e) {
    const list = [...e.target.files]
    e.target.value = ''
    await guard(() => addFolderInput(list, currentId, encrypt))
    await refreshAll()
  }

  let modalRun = null
  async function submitModal(value) {
    const m = modal
    const run = {}
    modal = { ...m, busy: true, error: '' }
    modalRun = run
    try {
      await m.action(value)
      if (modal?.busy && modalRun === run) modal = null
    } catch (err) {
      // Closed in the meantime: the message still has to show up somewhere.
      if (modal?.busy && modalRun === run) modal = { ...m, busy: false, error: err.message, value }
      else error = err.message
    }
  }

  // Conflicts of parallel uploads queue up, so only one question shows at a time.
  let conflictChain = Promise.resolve()
  uploads.resolveConflict = (name) => {
    const answer = conflictChain.then(() => new Promise((resolve) => (conflict = { name, resolve })))
    conflictChain = answer.catch(() => {})
    return answer
  }
  // Also for uploads into subfolders: the sizes shown here include them.
  uploads.onDone = () => {
    if (mode === 'files') load()
  }

  let lastJobs = 0
  let lastVerified = -1
  function gotVerify(check) {
    verify = check
    if (lastVerified !== -1 && check.done !== lastVerified) load()
    lastVerified = check.done
  }
  function gotJobs(list) {
    jobs = list
    syncJobs(list)
    if (list.length !== lastJobs) load()
    lastJobs = list.length
  }

  // Without the event stream everything is polled, as before.
  async function poll() {
    const folder = currentId
    const [list, check, st, open] = await Promise.all([api('/jobs'), api('/verify'), api('/stats'), api(`/nodes/${folder}/uploads`)].map((p) => p.catch(() => null)))
    if (st) stats = st
    if (open && folder === currentId) unfinished = open
    if (check) gotVerify(check)
    if (list) gotJobs(list)
  }

  // Changes from elsewhere (another tab, the app, SFTP) arrive as events and
  // reload the folder, a little delayed so a burst of changes loads once.
  let reloadTimer = 0
  function reloadSoon() {
    clearTimeout(reloadTimer)
    reloadTimer = setTimeout(refreshAll, 250)
  }

  // The Android app opens its admin pages as #settings, #logs or #shares.
  // Untracked, or every later change of the view would run this again.
  $effect(() =>
    untrack(() => {
      loadRoot()
      const hash = location.hash.slice(1)
      if (hash === 'settings') modal = { type: 'settings' }
      if (hash === 'logs' || hash === 'shares') setMode(hash)
      else load()
      if (!live()) poll()
    }),
  )

  $effect(() => {
    const offs = [
      on('stats', (st) => (stats = st)),
      on('verify', gotVerify),
      on('jobs', gotJobs),
      on('files', reloadSoon),
      on('open', reloadSoon),
    ]
    const timer = setInterval(() => {
      if (!live()) poll()
      // A small file can reach Telegram before this page knows its id, so no
      // event would ever finish it.
      else if (uploads.items.some((i) => i.state === 'server' && !i.job)) api('/jobs').then(gotJobs, () => {})
    }, 2000)
    return () => {
      offs.forEach((off) => off())
      clearInterval(timer)
      clearTimeout(reloadTimer)
    }
  })

  const shareClosed = () => {
    modal = null
    load()
  }

  const pendingTotal = $derived(uploads.items.filter((i) => ['queued', 'running', 'server'].includes(i.state)).length)
</script>

<svelte:window
  bind:innerWidth={windowWidth}
  onkeydown={onKey}
  onclick={() => (menu = null)}
  onpointerdowncapture={(e) => { if (menu && !e.target.closest?.('.menu, [aria-haspopup]')) menu = null }}
  ondragover={catchFiles}
  ondrop={catchFiles}
/>

{#snippet uploadActions(row)}
  <span class="tmp-actions">
    {#if row.item?.state === 'error'}<button class="secondary" onclick={() => retryUpload(row.item)}>Wiederholen</button>{/if}
    {#if !row.item}<button class="secondary" title="Die Datei noch einmal auswählen, der Upload läuft dort weiter" onclick={() => chooseResume(row.upload)}>Fortsetzen</button>{/if}
    <button class="secondary" onclick={() => discardUpload(row)}>Verwerfen</button>
  </span>
{/snippet}

{#snippet navLink(id, icon, label, count)}
  <button class="link" class:active={mode === id} aria-current={mode === id ? 'page' : undefined} onclick={() => setMode(id)}>
    <Icon name={icon} /><span>{label}</span>{#if count}<b class="count">{count}</b>{/if}
  </button>
{/snippet}

{#snippet sortHead(key, label)}
  <button onclick={() => sortBy(key)}>
    <span>{label}</span>{#if sort.key === key}<i class="arrow" class:desc={sort.dir < 0}><Icon name="up" size={13} /></i>{/if}
  </button>
{/snippet}

<input type="file" hidden bind:this={resumeInput} onchange={pickResume} />
<input type="file" multiple hidden bind:this={fileInput} onchange={pickFiles} />
<input type="file" webkitdirectory hidden bind:this={folderInput} onchange={pickFolder} />

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="app" oncontextmenu={(e) => { if (!e.target.closest('input, textarea')) e.preventDefault() }}>
  {#if navOpen}
    <button class="scrim" aria-label="Menü schließen" onclick={() => (navOpen = false)}></button>
  {/if}
  <aside class="nav" class:open={navOpen} aria-label="Navigation" oncontextmenu={navMenu}>
    <div class="brand">
      <FileIcon node={{ isDir: true }} size={26} open />
      <strong>Telegram Explorer</strong>
      <button class="icon only-narrow" aria-label="Menü schließen" onclick={() => (navOpen = false)}><Icon name="close" /></button>
    </div>

    <h2>Ordner</h2>
    <div class="tree" role="tree" aria-label="Ordner">
      {#if rootNode}
        <TreeNode node={rootNode} label="Dieser Speicher" currentId={mode === 'files' ? currentId : 0} version={treeVersion} onnavigate={go} ondropnodes={moveTo} oncontext={treeMenu} startOpen />
      {/if}
    </div>

    <div class="links">
      <h2>Verwaltung</h2>
      {@render navLink('shares', 'link', 'Freigaben', stats?.shares)}
      {@render navLink('trash', 'trash', 'Papierkorb', stats?.trashFiles)}
      {@render navLink('logs', 'history', 'Protokoll', 0)}
      <button class="link" onclick={() => { navOpen = false; modal = { type: 'settings' } }}><Icon name="settings" /><span>Einstellungen</span></button>
      {#if isApp}
        <button class="link" onclick={() => send({ type: 'lock' })}><Icon name="phone" /><span>App sperren</span></button>
        <button class="link" onclick={() => send({ type: 'appSettings' })}><Icon name="settings" /><span>App-Einstellungen</span></button>
      {/if}
    </div>

    <div class="account">
      <div class="who">
        <i aria-hidden="true">{(app.username ?? '?').slice(0, 1).toUpperCase()}</i>
        <div><strong>{app.username}</strong><small title={app.telegram?.user}>{app.telegram?.user ?? 'Telegram'}</small></div>
      </div>
      <button class="secondary" title="Tresor sperren" onclick={lockVault}><Icon name="lock" size={16} />Sperren</button>
      <button class="secondary" onclick={logout}><Icon name="logout" size={16} />Abmelden</button>
    </div>
  </aside>

  <div class="main">
    <div class="address">
      <button class="icon only-narrow" aria-label="Menü" aria-expanded={navOpen} onclick={() => (navOpen = true)}><Icon name="menu" /></button>
      <div class="steps">
        <button class="icon" aria-label="Zurück" title="Zurück" disabled={mode === 'files' && !back.length} onclick={goBack}><Icon name="back" /></button>
        <button class="icon" aria-label="Vorwärts" title="Vorwärts" disabled={mode !== 'files' || !forward.length} onclick={goForward}><Icon name="forward" /></button>
        <button class="icon" aria-label="Übergeordneter Ordner" title="Übergeordneter Ordner" disabled={mode !== 'files' || path.length < 2} onclick={goUp}><Icon name="up" /></button>
      </div>
      <nav class="crumbs" aria-label="Pfad">
        {#if mode === 'trash'}
          <span class="crumb static">Papierkorb</span>
        {:else if mode === 'shares'}
          <span class="crumb static">Freigaben</span>
        {:else if mode === 'logs'}
          <span class="crumb static">Protokoll</span>
        {:else if mode === 'search'}
          <span class="crumb static">Suchergebnisse für „{query}“</span>
        {:else}
          {#each path as part, i (part.id)}
            {#if i > 0}<Icon name="chevron" size={12} />{/if}
            <button class="crumb" class:here={i === path.length - 1} onclick={() => go(part.id)}>{part.name || 'Dieser Speicher'}</button>
          {/each}
        {/if}
      </nav>
      <button class="icon" aria-label="Aktualisieren" title="Aktualisieren (F5)" onclick={refreshAll}><Icon name="refresh" /></button>
      <label class="search">
        <Icon name="search" size={16} />
        <input type="search" placeholder="Suchen" aria-label="Suchen" bind:value={query} oninput={onSearch} />
      </label>
    </div>

    {#if mode === 'files' || mode === 'search' || mode === 'trash'}
      <div class="toolbar" class:bin={mode === 'trash'} class:picked={selection.length} role="toolbar" aria-label="Aktionen">
        {#if mode === 'trash'}
          <button class="secondary" aria-label="Wiederherstellen" title="Wiederherstellen" disabled={!selection.length} onclick={() => restore()}><Icon name="restore" /><span>Wiederherstellen</span></button>
          <button class="secondary warnish" aria-label="Endgültig löschen" title="Endgültig löschen (Entf)" disabled={!selection.length} onclick={() => purge()}><Icon name="trash" /><span>Endgültig löschen</span></button>
          <button class="secondary warnish" disabled={!items.length} onclick={() => purge(items)}>Papierkorb leeren</button>
        {:else}
          <div class="create">
            <button class="primary" disabled={mode !== 'files'} onclick={uploadMenu} aria-haspopup="menu" aria-expanded={menu?.id === 'upload'}>
              <Icon name="upload" />Hochladen<Icon name="down" size={14} />
            </button>
            <button class="secondary" aria-label="Neuer Ordner" title="Neuer Ordner" disabled={mode !== 'files'} onclick={() => newFolder()}><Icon name="folderPlus" /><span>Neuer Ordner</span></button>
            <button class="secondary text-doc" aria-label="Neues Textdokument" title="Neues Textdokument" disabled={mode !== 'files'} onclick={() => newTextDocument()}><Icon name="note" /><span>Textdokument</span></button>
            <button
              class="secondary mode"
              class:plain={!encrypt}
              disabled={mode !== 'files'}
              title="{encrypt ? 'Verschlüsselt' : 'Unverschlüsselt'}: gilt für den nächsten Upload in diesem Ordner"
              aria-label="Uploads verschlüsseln"
              aria-pressed={encrypt}
              onclick={() => (encrypt = !encrypt)}
            >
              <Icon name={encrypt ? 'lock' : 'unlock'} /><span>{encrypt ? 'Verschlüsselt' : 'Unverschlüsselt'}</span>
            </button>
          </div>
          <button class="secondary only-narrow unpick" aria-label="Auswahl aufheben" onclick={() => (selected = new Set())}><Icon name="close" size={16} />{selection.length}</button>
          <div class="group selection" role="group" aria-label="Auswahl">
            <button aria-label="Herunterladen" title="Herunterladen" disabled={!selection.length} onclick={() => download()}><Icon name="download" /></button>
            <button aria-label="Teilen" title="Teilen" disabled={!single} onclick={() => (modal = { type: 'share', node: single })}><Icon name="share" /></button>
            <button aria-label="Umbenennen" title="Umbenennen (F2)" disabled={!single} onclick={() => rename()}><Icon name="rename" /></button>
            <button aria-label="Ausschneiden" title="Ausschneiden (Strg+X)" disabled={!selection.length} onclick={cut}><Icon name="cut" /></button>
            <button class="paste" aria-label="Einfügen" title="Einfügen (Strg+V)" disabled={!clipboard.length || mode !== 'files'} onclick={paste}><Icon name="paste" /></button>
            <button class="danger" aria-label="Löschen" title="Löschen (Entf)" disabled={!selection.length} onclick={() => remove()}><Icon name="trash" /></button>
          </div>
          <button class="secondary check" aria-label="Ordner prüfen" title="Prüft ohne Download, ob alle Dateien in diesem Ordner noch bei Telegram liegen" disabled={mode !== 'files'} onclick={() => verifyNodes([currentId])}><Icon name="shield" /><span>Ordner prüfen</span></button>
        {/if}
        <span class="grow"></span>
        {#if view === 'details' && windowWidth >= 760}
          <button class="secondary cols" aria-label="Spalten" title="Spalten auswählen" aria-haspopup="menu" aria-expanded={menu?.id === 'columns'} onclick={showColumnMenu}><Icon name="columns" /><span>Spalten</span></button>
        {/if}
        <div class="group" role="group" aria-label="Ansicht">
          <button class:on={view === 'details'} aria-pressed={view === 'details'} aria-label="Details" title="Details" onclick={() => setView('details')}><Icon name="list" /></button>
          <button class:on={view === 'icons'} aria-pressed={view === 'icons'} aria-label="Große Symbole" title="Große Symbole" onclick={() => setView('icons')}><Icon name="grid" /></button>
        </div>
      </div>
    {/if}

    {#if sharedCount && mode === 'files'}
      <div class="shared-banner" role="status">
        <span>{sharedCount === 1 ? '1 geteilte Datei' : `${sharedCount} geteilte Dateien`} in diesen Ordner hochladen?</span>
        <button class="primary" onclick={uploadShared}>Hochladen</button>
        <button class="secondary" onclick={() => send({ type: 'sharedDrop' })}>Verwerfen</button>
      </div>
    {/if}

    {#if error}
      <div class="error" role="alert">
        <span>{error}</span>
        <button class="icon" aria-label="Meldung schließen" onclick={() => (error = '')}><Icon name="close" size={14} /></button>
      </div>
    {/if}

    <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions -->
    <main
      class="pane"
      aria-label="Dateien"
      oncontextmenu={(e) => showMenu(e, null)}
      onclick={(e) => { if (e.target === e.currentTarget || e.target.classList.contains('grid')) selected = new Set() }}
      ondragover={(e) => { if (hasFiles(e) && mode === 'files') { e.preventDefault(); dragging = true } }}
      ondragleave={(e) => { if (!e.currentTarget.contains(e.relatedTarget)) dragging = false }}
      ondrop={onDrop}
    >
      <div class="scroll">
        {#if mode === 'shares'}
          <Shares version={treeVersion} onreveal={reveal} onerror={(m) => (error = m)} />
        {:else if mode === 'logs'}
          <Logs version={treeVersion} onerror={(m) => (error = m)} />
        {:else if items.length === 0 && unfinishedRows.length === 0}
          <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
          <div class="empty">
            {#if !loaded}
              <p>Wird geladen …</p>
            {:else if mode === 'trash'}
              <Icon name="trash" size={44} />
              <p>Der Papierkorb ist leer.</p>
            {:else if mode === 'search'}
              <Icon name="search" size={44} />
              <p>Keine Treffer.</p>
            {:else}
              <Icon name="folder" size={44} />
              <p>Dieser Ordner ist leer.</p>
              <small>Dateien hierher ziehen oder über „Hochladen“ auswählen.</small>
            {/if}
          </div>
        {:else if view === 'details'}
          <table class:thumbs={hasThumbs} style="min-width:{tableWidth}px">
            <thead>
              <tr oncontextmenu={showColumnMenu}>
                <th aria-sort={sort.key === 'name' ? (sort.dir > 0 ? 'ascending' : 'descending') : undefined}>{@render sortHead('name', 'Name')}</th>
                {#each shownColumns as col (col.key)}
                  <th class:right={col.right} style="width:{widthOf(col)}px" aria-sort={sort.key === col.key ? (sort.dir > 0 ? 'ascending' : 'descending') : undefined}>
                    {@render sortHead(col.key, columnLabel(col))}
                    <!-- svelte-ignore a11y_no_static_element_interactions -->
                    <span class="grip" onpointerdown={(e) => startResize(e, col)}></span>
                  </th>
                {/each}
              </tr>
            </thead>
            <tbody>
              {#each sorted as node (node.id)}
                <tr
                  id="item-{node.id}"
                  class:selected={selected.has(node.id)}
                  class:cut={clipboard.includes(node.id)}
                  draggable={canEdit}
                  onclick={(e) => clickItem(e, node)}
                  ondblclick={() => open(node)}
                  oncontextmenu={(e) => showMenu(e, node)}
                  ondragstart={(e) => onDragStart(e, node)}
                  ondragover={(e) => { if (node.isDir && !hasFiles(e)) e.preventDefault() }}
                  ondrop={(e) => dropOnFolder(e, node)}
                >
                  <td class="c-name">
                    <div class="cell">
                      <span class="pic"><FileIcon {node} size={node.thumb ? 40 : 22} thumb /></span><span class="label" title={node.name}>{node.name}</span>
                      {#if node.shared}<i class="shared" title="Wird geteilt"><Icon name="link" size={15} /></i>{/if}
                    </div>
                  </td>
                  {#each shownColumns as col (col.key)}
                    <td class:right={col.right} class:mono={col.mono} class:bad={col.key === 'state' && (node.verifyStatus === 'bad' || node.state === 'failed')} title={col.text(node)}>{col.text(node)}</td>
                  {/each}
                </tr>
              {/each}
              {#each unfinishedRows as row (row.key)}
                <tr class="tmp">
                  <td class="c-name" colspan={windowWidth < 760 ? shownColumns.length + 1 : 1}>
                    <div class="cell">
                      <span class="pic"><FileIcon node={{ name: row.name, isDir: false, encrypted: row.encrypted }} size={22} /></span><span class="label">{row.name}<span class="ext">.tmp</span></span>
                      {#if windowWidth < 760}{@render uploadActions(row)}{/if}
                    </div>
                  </td>
                  {#if windowWidth >= 760}
                    <td colspan={Math.max(1, shownColumns.length)}>
                      <div class="tmp-line">
                        <progress max={row.size || 1} value={row.received}></progress>
                        <span class="tmp-text" title={rowState(row)}>{rowState(row)}</span>
                        {@render uploadActions(row)}
                      </div>
                    </td>
                  {/if}
                </tr>
              {/each}
            </tbody>
          </table>
        {:else}
          <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
          <div class="grid">
            {#each sorted as node (node.id)}
              <button
                id="item-{node.id}"
                class="tile"
                class:selected={selected.has(node.id)}
                class:cut={clipboard.includes(node.id)}
                draggable={canEdit}
                title={node.name}
                onclick={(e) => clickItem(e, node)}
                ondblclick={() => open(node)}
                oncontextmenu={(e) => showMenu(e, node)}
                ondragstart={(e) => onDragStart(e, node)}
                ondragover={(e) => { if (node.isDir && !hasFiles(e)) e.preventDefault() }}
                ondrop={(e) => dropOnFolder(e, node)}
              >
                <span class="media"><FileIcon {node} size={node.thumb ? 88 : 60} thumb /></span>
                <span class="caption">{node.name}</span>
                {#if node.shared}<i class="shared corner" title="Wird geteilt"><Icon name="link" size={15} /></i>{/if}
              </button>
            {/each}
            {#each unfinishedRows as row (row.key)}
              <div class="tile tmp" title={rowState(row)}>
                <span class="media"><FileIcon node={{ name: row.name, isDir: false, encrypted: row.encrypted }} size={60} /></span>
                <span class="caption">{row.name}<span class="ext">.tmp</span></span>
                <progress max={row.size || 1} value={row.received}></progress>
                {@render uploadActions(row)}
              </div>
            {/each}
          </div>
        {/if}
      </div>
      {#if dragging}
        <div class="dropzone"><Icon name="upload" size={36} /><p>Hier ablegen, {encrypt ? 'wird verschlüsselt' : 'wird NICHT verschlüsselt'}</p></div>
      {/if}
    </main>

    <footer class="status">
      {#if mode !== 'shares' && mode !== 'logs'}
        <span>{items.length} {items.length === 1 ? 'Element' : 'Elemente'}</span>
      {/if}
      {#if selection.length}
        <span class="picked-count">{selection.length} ausgewählt{totalSize ? `, ${formatSize(totalSize)}` : ''}</span>
      {/if}
      <span class="grow"></span>
      {#if stats}
        <span
          class="stats"
          title="Ordner: {stats.folders} · Verschlüsselt: {stats.encrypted} · Unverschlüsselt: {stats.plain} · Nicht geprüft: {stats.unverified} · Aktive Freigaben: {stats.shares} · Bei Telegram belegt: {formatSize(stats.stored)} · Papierkorb: {stats.trashFiles} Dateien, {formatSize(stats.trashSize)}"
        >
          <span>{stats.files} Dateien</span>
          <span>{formatSize(stats.size)}</span>
          <span class="s3">{stats.segments} Segmente</span>
          <span class="s2">Papierkorb: {formatSize(stats.trashSize)}</span>
          <span class="s2">Letzter Upload: {stats.lastUpload ? formatDate(stats.lastUpload) : 'noch keiner'}</span>
          <span class="s3">Freigaben: {stats.shares}</span>
        </span>
        {#if stats.corrupted}<span class="alarm">{stats.corrupted} beschädigt</span>{/if}
      {/if}
      {#if stats?.speed}<SpeedControl speed={stats.speed} onchange={poll} onerror={(msg) => (error = msg)} />{/if}
      <span class="sync" class:busy={pendingTotal} title={app.telegram?.user}>{pendingTotal ? `${pendingTotal} Übertragung${pendingTotal === 1 ? '' : 'en'} aktiv` : 'Alles synchron'}</span>
    </footer>
  </div>
</div>

<UploadPanel {verify} onverifychange={poll} onerror={(msg) => (error = msg)} />

{#if menu}
  {#key menu}
    <div class="menu" role="menu" tabindex="-1" use:placeMenu onclick={(e) => { if (menu.keep) e.stopPropagation() }} oncontextmenu={(e) => e.preventDefault()}>
      {#if menu.title}<div class="menu-title">{menu.title}</div>{/if}
      {#each menu.entries as entry, i (i)}
        {#if entry.sep}
          <hr />
        {:else}
          <button role={entry.checked ? 'menuitemcheckbox' : 'menuitem'} aria-checked={entry.checked?.()} class:danger={entry.danger} class:bold={entry.bold} onclick={entry.action}>
            {#if entry.checked}
              <span class="mi box" class:on={entry.checked()}>{#if entry.checked()}<Icon name="check" size={13} />{/if}</span>
            {:else}
              <span class="mi"><Icon name={entry.icon} /></span>
            {/if}
            <span class="text">{entry.label}</span>
            {#if entry.keys}<kbd>{entry.keys}</kbd>{/if}
          </button>
        {/if}
      {/each}
    </div>
  {/key}
{/if}

{#if editing}
  {#key editing.id}
    <Editor bind:this={editor} node={editing} onclose={() => (editing = null)} onsaved={() => load()} onopen={(n) => { load(); editing = n }} />
  {/key}
{/if}

{#if modal?.type === 'prompt'}
  <Dialog title={modal.title} onclose={() => (modal = null)}>
    <form class="form" onsubmit={(e) => { e.preventDefault(); submitModal(new FormData(e.target).get('value')) }}>
      <!-- svelte-ignore a11y_autofocus -->
      <label>{modal.label}<input name="value" value={modal.value} required autofocus autocomplete="off" onfocus={(e) => e.target.select()} /></label>
      {#if modal.error}<p class="err" role="alert">{modal.error}</p>{/if}
      <div class="actions">
        <button type="submit" class="primary" disabled={modal.busy}>OK</button>
        <button type="button" class="secondary" onclick={() => (modal = null)}>Abbrechen</button>
      </div>
    </form>
  </Dialog>
{:else if modal?.type === 'confirm'}
  <Dialog title={modal.title} onclose={() => (modal = null)}>
    <p>{modal.text}</p>
    {#if modal.error}<p class="err" role="alert">{modal.error}</p>{/if}
    <div class="actions">
      <button class={modal.danger ? 'destructive' : 'primary'} disabled={modal.busy} onclick={() => submitModal()}>{modal.ok}</button>
      <button class="secondary" onclick={() => (modal = null)}>Abbrechen</button>
    </div>
  </Dialog>
{:else if modal?.type === 'preview'}
  <Preview node={modal.node} onclose={() => (modal = null)} ondownload={() => download([modal.node])} />
{:else if modal?.type === 'share'}
  <ShareDialog node={modal.node} onclose={shareClosed} />
{:else if modal?.type === 'props'}
  <Properties node={modal.node} onclose={() => (modal = null)} onchange={refreshAll} />
{:else if modal?.type === 'settings'}
  <Settings {app} onclose={() => (modal = null)} />
{/if}

{#if conflict}
  {#key conflict}
    <Dialog title="Datei existiert bereits" onclose={() => answerConflict('skip')}>
      <p>„{conflict.name}“ ist in diesem Ordner schon vorhanden. Die alte Version wandert beim Ersetzen in den Papierkorb.</p>
      <div class="actions">
        <button class="primary" onclick={() => answerConflict('replace')}>Ersetzen</button>
        <button class="secondary" onclick={() => answerConflict('skip')}>Überspringen</button>
      </div>
    </Dialog>
  {/key}
{/if}

<style>
  .app {
    height: 100vh;
    height: 100dvh;
    display: flex;
    /* On phones anything wider than the screen would shift menus and dialogs. */
    overflow: hidden;
    background: var(--bg);
  }
  .grow {
    flex: 1;
  }
  .only-narrow {
    display: none !important;
  }

  /* Sidebar */
  .nav {
    width: 264px;
    flex: none;
    display: flex;
    flex-direction: column;
    min-height: 0;
    padding: 0 12px 12px;
    background: var(--surface);
    border-right: 1px solid var(--line-strong);
  }
  .brand {
    display: flex;
    align-items: center;
    gap: 10px;
    height: 60px;
    padding: 0 6px;
    flex: none;
  }
  .brand strong {
    flex: 1;
    font-size: 16px;
    font-weight: 700;
    letter-spacing: -0.01em;
  }
  .nav h2 {
    margin: 0;
    padding: 6px 10px;
    font-size: 12px;
    font-weight: 600;
    color: var(--muted);
  }
  .tree {
    flex: 1;
    overflow: auto;
    min-height: 60px;
  }
  .links {
    padding-top: 6px;
    margin-top: 6px;
    border-top: 1px solid var(--line);
    display: grid;
    gap: 2px;
    flex: none;
  }
  .link {
    display: flex;
    align-items: center;
    gap: 12px;
    width: 100%;
    height: 36px;
    padding: 0 10px;
    border: 0;
    border-radius: var(--radius);
    background: none;
    text-align: left;
    cursor: pointer;
  }
  .link > :global(svg) {
    color: var(--muted);
    flex: none;
  }
  .link span {
    flex: 1;
  }
  .link:hover {
    background: var(--hover);
  }
  .link.active {
    background: var(--accent);
    color: var(--on-accent);
    font-weight: 600;
  }
  .link.active > :global(svg) {
    color: inherit;
  }
  .count {
    min-width: 24px;
    padding: 1px 7px;
    border-radius: 99px;
    background: var(--accent-soft);
    color: var(--accent);
    font-size: 12px;
    font-weight: 600;
    text-align: center;
  }
  .account {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 8px;
    margin-top: 10px;
    padding: 10px;
    border: 1px solid var(--line);
    border-radius: var(--radius-l);
    background: var(--surface-2);
    flex: none;
  }
  .who {
    grid-column: 1 / -1;
    display: flex;
    align-items: center;
    gap: 10px;
    min-width: 0;
  }
  .who i {
    display: grid;
    place-items: center;
    width: 34px;
    height: 34px;
    flex: none;
    border-radius: 50%;
    background: var(--accent);
    color: var(--on-accent);
    font-style: normal;
    font-weight: 700;
  }
  .who div {
    display: grid;
    min-width: 0;
    line-height: 1.3;
  }
  .who strong,
  .who small {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .who small {
    color: var(--muted);
    font-size: 12px;
  }
  .account button {
    height: 34px;
    padding: 0 6px;
    gap: 6px;
    font-size: 13px;
  }
  .scrim {
    position: fixed;
    inset: 0;
    z-index: 35;
    border: 0;
    background: rgb(8 16 28 / 0.5);
  }

  /* Path, search and actions */
  .main {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    container: main / inline-size;
  }
  .address {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 11px 14px 0;
    flex: none;
  }
  .steps {
    display: flex;
    flex: none;
  }
  .crumbs {
    flex: 1;
    min-width: 0;
    height: var(--control);
    display: flex;
    align-items: center;
    gap: 2px;
    padding: 0 6px;
    border: 1px solid var(--line-strong);
    border-radius: var(--radius);
    background: var(--surface);
    color: var(--muted);
    overflow: hidden;
  }
  .crumbs > :global(svg) {
    flex: none;
  }
  .crumb {
    border: 0;
    background: none;
    color: var(--muted);
    padding: 3px 8px;
    border-radius: var(--radius-s);
    cursor: pointer;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    min-width: 0;
  }
  button.crumb:hover {
    background: var(--hover);
    color: var(--text);
  }
  .crumb.here,
  .crumb.static {
    color: var(--text);
    font-weight: 600;
  }
  .crumb.here {
    flex-shrink: 0.3;
  }
  .crumb.static {
    cursor: default;
  }
  .search {
    position: relative;
    width: 240px;
    flex: none;
    color: var(--muted);
  }
  .search > :global(svg) {
    position: absolute;
    left: 12px;
    top: 50%;
    transform: translateY(-50%);
    pointer-events: none;
  }
  .search input {
    width: 100%;
    padding-left: 36px;
    color: var(--text);
  }
  .toolbar {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 10px 14px 12px;
    flex: none;
    overflow-x: auto;
    scrollbar-width: none;
  }
  .toolbar::-webkit-scrollbar {
    display: none;
  }
  .toolbar button {
    flex: none;
  }
  .toolbar .primary,
  .toolbar .secondary {
    padding: 0 13px;
  }
  .create {
    display: flex;
    gap: 8px;
  }
  .mode[aria-pressed='true'] {
    border-color: var(--accent);
    background: var(--accent-soft);
    color: var(--accent);
  }
  .mode.plain {
    border-color: var(--warning);
    background: color-mix(in srgb, var(--warning) 16%, var(--surface));
    color: var(--warning-text);
  }
  .warnish:not(:disabled) {
    color: var(--danger);
  }
  .group {
    display: inline-flex;
    flex: none;
    height: var(--control);
    border: 1px solid var(--control-line);
    border-radius: var(--radius);
    background: var(--surface);
    box-shadow: var(--shadow-sm);
    overflow: hidden;
  }
  .group button {
    display: grid;
    place-items: center;
    width: 38px;
    padding: 0;
    border: 0;
    border-left: 1px solid var(--line);
    background: none;
    cursor: pointer;
  }
  .group button:first-child {
    border-left: 0;
  }
  .group button:hover:not(:disabled, .on) {
    background: var(--accent-soft);
    color: var(--accent);
  }
  .group button:focus-visible {
    outline-offset: -3px;
    border-radius: var(--radius);
  }
  .group button:disabled {
    color: color-mix(in srgb, var(--muted) 55%, transparent);
    cursor: default;
  }
  .group button.on {
    background: var(--accent);
    color: var(--on-accent);
  }
  .group button.danger:not(:disabled) {
    color: var(--danger);
  }
  .shared-banner,
  .error {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0 14px 10px;
    padding: 6px 8px 6px 16px;
    border: 1px solid var(--selected-line);
    border-radius: var(--radius);
    background: var(--selected);
    flex: none;
  }
  .address + .error {
    margin-top: 10px;
  }
  .shared-banner {
    flex-wrap: wrap;
  }
  .shared-banner span {
    flex: 1 1 200px;
  }
  .error {
    justify-content: space-between;
    border-color: var(--danger);
    background: color-mix(in srgb, var(--danger) 12%, var(--surface));
  }

  /* Files */
  .pane {
    flex: 1;
    min-height: 0;
    position: relative;
    margin: 0 14px;
    border: 1px solid var(--line-strong);
    border-radius: var(--radius-l);
    background: var(--surface);
    overflow: hidden;
  }
  .address + .pane {
    margin-top: 12px;
  }
  .scroll {
    height: 100%;
    overflow: auto;
  }
  table {
    width: 100%;
    border-collapse: separate;
    border-spacing: 0;
    table-layout: fixed;
  }
  th {
    position: sticky;
    top: 0;
    z-index: 1;
    background: var(--surface-2);
    border-bottom: 1px solid var(--line-strong);
    text-align: left;
    font-weight: 600;
    color: var(--muted);
    padding: 0;
  }
  th button {
    display: flex;
    align-items: center;
    gap: 5px;
    width: 100%;
    height: 38px;
    padding: 0 12px;
    border: 0;
    background: none;
    color: inherit;
    font-size: 13px;
    font-weight: 600;
    cursor: pointer;
    white-space: nowrap;
    overflow: hidden;
  }
  th button span {
    overflow: hidden;
    text-overflow: ellipsis;
  }
  th button:hover {
    color: var(--text);
    background: var(--hover);
  }
  th button:focus-visible {
    outline-offset: -3px;
  }
  th:first-child button {
    padding-left: 18px;
  }
  th.right button {
    justify-content: flex-end;
  }
  .arrow {
    display: inline-flex;
    flex: none;
    color: var(--accent);
  }
  .arrow.desc {
    transform: rotate(180deg);
  }
  .grip {
    position: absolute;
    top: 0;
    right: -4px;
    width: 9px;
    height: 100%;
    cursor: col-resize;
    z-index: 2;
    touch-action: none;
  }
  .grip::after {
    content: '';
    position: absolute;
    inset: 10px 4px;
    background: var(--line-strong);
  }
  .grip:hover::after {
    inset: 4px 3px;
    background: var(--accent);
  }
  /* The last handle would otherwise stick out and cause a scrollbar. */
  th:last-child .grip {
    right: 0;
  }
  td {
    height: 42px;
    padding: 0 12px;
    border-bottom: 1px solid var(--line);
    color: var(--muted);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  td.right {
    text-align: right;
    font-variant-numeric: tabular-nums;
  }
  td.mono {
    font: 12px Consolas, 'Cascadia Mono', monospace;
  }
  td.bad {
    color: var(--danger);
    font-weight: 600;
  }
  td.c-name {
    padding-left: 18px;
    color: var(--text);
  }
  tr {
    cursor: default;
  }
  tbody tr:hover {
    background: var(--hover);
  }
  tr.selected,
  tbody tr.selected:hover {
    background: var(--selected);
  }
  tr.selected td {
    border-bottom-color: var(--selected-line);
    color: var(--text);
  }
  tr.selected td.c-name {
    box-shadow: inset 4px 0 0 var(--accent);
  }
  tr.cut,
  .tile.cut {
    opacity: 0.5;
  }
  .cell {
    display: flex;
    align-items: center;
    gap: 12px;
    min-width: 0;
  }
  .pic {
    display: flex;
    flex: none;
    justify-content: center;
  }
  .thumbs .pic {
    width: 40px;
  }
  .thumbs td {
    height: 52px;
  }
  .label {
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .shared {
    display: inline-flex;
    flex: none;
    color: var(--accent);
    font-style: normal;
  }
  .shared.corner {
    position: absolute;
    top: 7px;
    right: 7px;
    padding: 4px;
    border-radius: 50%;
    background: var(--accent-soft);
  }
  .grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(132px, 1fr));
    gap: 8px;
    padding: 14px;
    align-content: start;
    min-height: 100%;
  }
  .tile {
    position: relative;
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 8px;
    padding: 12px 8px 10px;
    border: 1px solid transparent;
    border-radius: var(--radius-l);
    background: none;
    cursor: default;
    min-width: 0;
  }
  .tile .media {
    display: flex;
    align-items: center;
    justify-content: center;
    width: 88px;
    height: 88px;
    flex: none;
  }
  .tile:hover {
    background: var(--hover);
    border-color: var(--line-strong);
  }
  .tile.selected {
    background: var(--selected);
    border-color: var(--accent);
  }
  .caption {
    max-width: 100%;
    overflow: hidden;
    display: -webkit-box;
    -webkit-line-clamp: 2;
    line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow-wrap: anywhere;
    text-align: center;
  }
  .empty {
    height: 100%;
    min-height: 240px;
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 6px;
    padding: 16px;
    text-align: center;
    color: var(--muted);
    /* Clicks and right clicks belong to the pane behind. */
    pointer-events: none;
  }
  .empty p {
    margin: 4px 0 0;
    color: var(--text);
    font-size: 16px;
    font-weight: 600;
  }
  .dropzone {
    position: absolute;
    inset: 8px;
    z-index: 3;
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 8px;
    border: 2px dashed var(--accent);
    border-radius: var(--radius);
    background: color-mix(in srgb, var(--accent-soft) 92%, transparent);
    color: var(--accent);
    pointer-events: none;
  }
  .dropzone p {
    margin: 0;
    font-size: 16px;
    font-weight: 600;
  }
  .tmp {
    color: var(--muted);
  }
  .tmp .ext {
    opacity: 0.7;
  }
  .tmp progress {
    width: 120px;
    flex: none;
  }
  .tile.tmp progress {
    width: 100%;
  }
  .tmp-line {
    display: flex;
    align-items: center;
    gap: 10px;
  }
  .tmp-text {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .tmp-actions {
    display: inline-flex;
    flex-wrap: wrap;
    justify-content: center;
    gap: 6px;
    flex: none;
  }
  .cell .tmp-actions {
    margin-left: auto;
    flex-wrap: nowrap;
  }
  .tmp-actions button {
    height: 30px;
    padding: 0 10px;
    font-size: 13px;
  }

  /* Status */
  .status {
    display: flex;
    align-items: center;
    gap: 16px;
    height: 38px;
    padding: 0 18px;
    font-size: 12.5px;
    color: var(--muted);
    white-space: nowrap;
    flex: none;
  }
  .picked-count {
    color: var(--accent);
    font-weight: 600;
  }
  .stats {
    display: flex;
    gap: 16px;
    min-width: 0;
    overflow: hidden;
  }
  .alarm {
    color: var(--danger);
    font-weight: 600;
  }
  .sync {
    display: inline-flex;
    align-items: center;
    gap: 7px;
  }
  .sync::before {
    content: '';
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: #2f9e62;
  }
  .sync.busy::before {
    background: var(--accent);
    animation: pulse 1.4s ease-in-out infinite;
  }
  @keyframes pulse {
    50% {
      opacity: 0.3;
    }
  }

  /* Menus */
  .menu {
    position: fixed;
    z-index: 50;
    min-width: 230px;
    max-width: min(320px, calc(100vw - 16px));
    max-height: calc(100vh - 16px);
    max-height: calc(100dvh - 16px);
    overflow: auto;
    padding: 6px;
    background: var(--surface);
    border: 1px solid var(--line-strong);
    border-radius: var(--radius-l);
    box-shadow: var(--shadow-lg);
    outline: none;
  }
  .menu-title {
    padding: 6px 10px 8px;
    font-size: 12.5px;
    font-weight: 600;
    color: var(--muted);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .menu button {
    display: flex;
    align-items: center;
    gap: 12px;
    width: 100%;
    height: 36px;
    padding: 0 10px;
    border: 0;
    border-radius: var(--radius);
    background: none;
    text-align: left;
    white-space: nowrap;
    cursor: pointer;
  }
  .menu button:hover,
  .menu button:focus-visible {
    background: var(--accent-soft);
    outline: none;
  }
  .menu button.danger {
    color: var(--danger);
  }
  .menu button.danger:hover,
  .menu button.danger:focus-visible {
    background: color-mix(in srgb, var(--danger) 13%, var(--surface));
  }
  .menu button.bold {
    font-weight: 650;
  }
  .menu .text {
    flex: 1;
  }
  .menu kbd {
    font: inherit;
    font-size: 12px;
    font-weight: 400;
    color: var(--muted);
  }
  .mi {
    display: inline-flex;
    flex: none;
    color: var(--muted);
  }
  .danger .mi {
    color: inherit;
  }
  .mi.box {
    align-items: center;
    justify-content: center;
    width: 18px;
    height: 18px;
    border: 1px solid var(--control-line);
    border-radius: 5px;
    background: var(--field);
  }
  .mi.box.on {
    border-color: var(--accent);
    background: var(--accent);
    color: var(--on-accent);
  }
  .menu hr {
    border: 0;
    border-top: 1px solid var(--line);
    margin: 6px 4px;
  }

  .form label {
    display: block;
    font-weight: 600;
  }
  .form input {
    display: block;
    width: 100%;
    margin-top: 6px;
    font-weight: 400;
  }
  .actions {
    display: flex;
    gap: 8px;
    justify-content: flex-end;
    margin-top: 20px;
  }
  .err {
    color: var(--danger);
    margin: 10px 0 0;
  }

  @container main (max-width: 1240px) {
    .check span,
    .s3 {
      display: none;
    }
  }
  @container main (max-width: 1100px) {
    .toolbar:not(.bin) :is(.text-doc, .cols) span,
    .s2 {
      display: none;
    }
    .search {
      width: 190px;
    }
  }
  @container main (max-width: 940px) {
    .toolbar:not(.bin) .secondary:not(.mode) span {
      display: none;
    }
  }
  @container main (max-width: 840px) {
    .toolbar:not(.bin) .secondary span {
      display: none;
    }
  }
  @container main (max-width: 640px) {
    .toolbar .secondary span {
      display: none;
    }
    .stats,
    .picked-count ~ .sync {
      display: none;
    }
  }
  @media (max-width: 760px) {
    .only-narrow {
      display: inline-grid !important;
    }
    .nav {
      position: fixed;
      inset: 0 auto 0 0;
      z-index: 40;
      width: min(310px, 86vw);
      border-radius: 0 var(--radius-l) var(--radius-l) 0;
      box-shadow: var(--shadow-lg);
      overflow-y: auto;
      transform: translateX(-105%);
      visibility: hidden;
      transition:
        transform 0.16s ease-out,
        visibility 0.16s;
    }
    .nav.open {
      transform: none;
      visibility: visible;
    }
    .tree {
      min-height: 140px;
    }
    .address {
      flex-wrap: wrap;
      padding: 8px 8px 0;
      gap: 6px;
    }
    .crumbs {
      order: 1;
      flex: 1 1 100%;
    }
    .search {
      flex: 1;
      width: auto;
      min-width: 0;
    }
    .toolbar {
      padding: 8px;
    }
    /* With a selection its actions take the place of the ones for new files. */
    .toolbar.picked .create,
    .toolbar.picked .check,
    .toolbar:not(.picked) .unpick,
    .toolbar:not(.picked) .selection button:disabled,
    .toolbar:not(.picked) .selection:not(:has(button:enabled)) {
      display: none !important;
    }
    .toolbar .unpick {
      display: inline-flex !important;
    }
    .pane {
      margin: 0 8px;
      border-radius: var(--radius);
    }
    .address + .pane {
      margin-top: 8px;
    }
    .shared-banner,
    .error {
      margin: 0 8px 8px;
    }
    .status {
      gap: 10px;
      padding: 0 12px;
    }
    td.c-name,
    th:first-child button {
      padding-left: 12px;
    }
  }
  /* Phones and tablets: finger-sized targets and larger text. */
  @media (pointer: coarse) {
    .link {
      height: 48px;
      gap: 14px;
    }
    .account button {
      height: 44px;
      font-size: 15px;
    }
    .toolbar .secondary,
    .toolbar .primary {
      min-width: 46px;
    }
    .group button {
      width: 46px;
    }
    th button {
      height: 42px;
    }
    td {
      height: 56px;
    }
    .grid {
      grid-template-columns: repeat(auto-fill, minmax(130px, 1fr));
    }
    .status {
      height: 44px;
      font-size: 13px;
    }
    .menu button {
      height: 48px;
    }
    .menu kbd {
      display: none;
    }
    .tmp-actions button {
      height: 40px;
    }
  }
  /* On a phone a menu is a sheet at the bottom, within reach of the thumb. */
  @media (pointer: coarse) and (max-width: 760px) {
    .menu {
      inset: auto 8px 8px !important;
      max-width: none;
      box-shadow: 0 0 0 100vmax rgb(8 16 28 / 0.45);
    }
  }
</style>
