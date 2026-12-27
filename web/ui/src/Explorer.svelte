<script>
  import { tick, untrack } from 'svelte'
  import { api, compareNames, editable, EDIT_LIMIT, formatDate, formatSize, kindOf, post, ROOT } from './api.js'
  import { COLUMNS, labelOf, prefs, toggleColumn } from './columns.svelte.js'
  import Dialog from './Dialog.svelte'
  import FileList from './FileList.svelte'
  import Icon from './Icon.svelte'
  import { live, on } from './live.js'
  import Menu from './Menu.svelte'
  import { isApp, onBack, onMessage, send as tellApp } from './native.js'
  import { cachedFolder, contentUrl, downloadUrl, endShares, fetchFolder, isRemote, isRoot, KINDS, makeFolder, removeEntries, renameEntry, rootOf, search, send, split, storageOf } from './places.js'
  import Sidebar from './Sidebar.svelte'
  import SpeedControl from './SpeedControl.svelte'
  import { loadRemotes, remoteById, remotes, remotesKnown, setRemotes } from './storages.svelte.js'
  import { loadFolders, refreshStorage, reveal as revealInTree } from './tree.svelte.js'
  import UploadPanel from './UploadPanel.svelte'
  import { addDropped, addFolderInput, cancel as cancelUpload, enqueue, resume, retry as retryUpload, syncJobs, syncTransfers, transfers, uploads } from './uploads.svelte.js'

  // onconnect() leads to the login of Telegram.
  let { app, onlogout, onconnect } = $props()

  // Parts that are not needed for the first view load right after it.
  const PARTS = {
    editor: () => import('./Editor.svelte'),
    settings: () => import('./Settings.svelte'),
    share: () => import('./ShareDialog.svelte'),
    shares: () => import('./Shares.svelte'),
    logs: () => import('./Logs.svelte'),
    preview: () => import('./Preview.svelte'),
    props: () => import('./Properties.svelte'),
  }
  let parts = $state.raw({})
  async function need(name) {
    if (parts[name]) return
    try {
      const part = (await PARTS[name]()).default
      parts = { ...parts, [name]: part }
    } catch {
      error = 'Ein Teil der Oberfläche konnte nicht geladen werden. Bitte die Seite neu laden.'
    }
  }
  $effect(() => {
    const load = async () => {
      for (const name in PARTS) await need(name)
    }
    const later = window.requestIdleCallback ?? ((fn) => setTimeout(fn, 600))
    const id = later(() => untrack(load))
    return () => (window.cancelIdleCallback ?? clearTimeout)(id)
  })

  // The Telegram storage is missing when the server runs without it, and stays
  // closed while nobody is logged in there.
  const step = $derived(app.telegram?.step)
  const hasTelegram = $derived(step !== 'off')
  const telegramOut = $derived(['phone', 'code', 'password'].includes(step))
  const storages = $derived([
    ...(hasTelegram ? [{ id: 0, kind: 'telegram', name: 'Telegram', error: telegramOut ? 'Nicht angemeldet' : step === 'connecting' ? 'Verbindung wird aufgebaut' : '' }] : []),
    ...remotes(),
  ])

  let mode = $state('files') // files | search | trash | shares | logs
  let currentId = $state(ROOT)
  let path = $state.raw([])
  let items = $state.raw([])
  let unfinished = $state.raw([])
  let selected = $state.raw(new Set())
  let anchor = $state(null)
  let back = $state.raw([])
  let forward = $state.raw([])
  let view = $state(readView())
  let sort = $state.raw({ key: 'name', dir: 1 })
  let query = $state('')
  let partial = $state(false) // the search did not get through everything
  let encrypt = $state(true)
  let clipboard = $state.raw({ ids: [], move: false })
  let version = $state(0)
  let verify = $state.raw(null)
  let stats = $state.raw(null)
  let menu = $state.raw(null)
  let menuView = $state()
  let modal = $state.raw(null)
  let conflict = $state.raw(null) // apart from modal, an upload waits for the answer
  let editing = $state.raw(null) // the file open in the text editor
  let editor = $state()
  let error = $state('')
  let dragging = $state(false)
  let navOpen = $state(false)
  let loaded = $state(false)
  let slow = $state(false)
  let list = $state()
  let perRow = $state(1)
  let fileInput = $state()
  let resumeInput = $state()
  let folderInput = $state()
  let resumeTarget = null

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

  const listed = $derived(mode === 'files' || mode === 'search' || mode === 'trash')
  const here = $derived(mode === 'trash' ? 0 : storageOf(currentId))
  const storage = $derived(storages.find((s) => s.id === storageOf(currentId)))
  const home = $derived(hasTelegram && !telegramOut ? ROOT : remotes().length ? rootOf(remotes()[0].id) : null)
  // Without any storage there is nothing to show but the way to add one.
  const homeless = $derived(home === null && remotesKnown() && mode === 'files')

  const sorted = $derived.by(() => {
    const { key, dir } = sort
    const value = COLUMNS.find((c) => c.key === key)?.value
    const dirs = items.filter((n) => n.isDir)
    const files = items.filter((n) => !n.isDir)
    const byName = (a, b) => compareNames(a.name, b.name)
    const order = value
      ? (a, b) => {
          const [x, y] = [value(a), value(b)]
          return (typeof x === 'string' && typeof y === 'string' ? compareNames(x, y) : x < y ? -1 : x > y ? 1 : 0) * dir || byName(a, b)
        }
      : (a, b) => byName(a, b) * dir
    return [...dirs.sort(order), ...files.sort(order)]
  })

  // Unfinished uploads: the ones running here, and the ones only the server
  // still knows about, for example after the browser was closed.
  const unfinishedRows = $derived.by(() => {
    if (mode !== 'files') return []
    const local = uploads.items.filter((i) => i.parentId === currentId && ['queued', 'running', 'error'].includes(i.state))
    const ids = new Set(local.map((i) => i.id))
    return [
      ...local.map((item) => ({ key: `local-${item.key}`, name: item.name, size: item.file.size, received: item.sent, item })),
      ...unfinished.filter((u) => u.parentId === currentId && !ids.has(u.id)).map((upload) => ({ ...upload, key: upload.id, upload })),
    ]
  })

  const selection = $derived(selected.size ? sorted.filter((n) => selected.has(n.id)) : [])
  const single = $derived(selection.length === 1 ? selection[0] : null)
  const canEdit = $derived(mode === 'files' || mode === 'search')
  const totalSize = $derived(selection.reduce((sum, n) => sum + n.size, 0))
  const cutIds = $derived(clipboard.move ? new Set(clipboard.ids) : null)

  async function guard(fn) {
    try {
      error = ''
      return await fn()
    } catch (err) {
      error = err.message
    }
  }

  function showFolder(id, data) {
    path = data.path
    items = data.children
    unfinished = data.uploads
    revealInTree(data.path)
    if (encryptFor !== id) {
      encryptFor = id
      encrypt = data.encryptDefault ?? false
    }
  }

  // Only the newest load counts, an older answer may arrive after it. Loads also
  // run in the background, so they leave messages of the user's own actions alone.
  let loads = 0
  let searchTimer
  let slowTimer
  let searching = null
  let loadFailed = $state(false)
  let encryptFor = null // the toggle keeps its state while a folder stays open
  async function load() {
    if (!listed) {
      version++
      return
    }
    const run = ++loads
    searching?.abort()
    clearTimeout(slowTimer)
    slowTimer = setTimeout(() => (slow = true), 250)
    try {
      if (mode === 'trash') {
        const trash = await api('/trash')
        if (run !== loads) return
        items = trash
      } else if (mode === 'search') {
        searching = new AbortController()
        const found = await search(currentId, query, searching.signal)
        if (run !== loads) return
        items = found.items
        partial = !found.complete
      } else {
        const id = currentId
        const data = await fetchFolder(id)
        if (run !== loads) return
        showFolder(id, data)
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
    clearTimeout(slowTimer)
    slow = false
    loaded = true
    if (selected.size) {
      const alive = new Set(items.map((n) => n.id))
      if ([...selected].some((id) => !alive.has(id))) selected = new Set([...selected].filter((id) => alive.has(id)))
    }
  }

  function leaveView() {
    clearTimeout(searchTimer)
    query = ''
    error = ''
    partial = false
    selected = new Set()
    anchor = null
    navOpen = false
  }

  // Where every folder was scrolled to, for the way back.
  const positions = new Map()

  async function go(id, { remember = true, restore = false } = {}) {
    if (!isRemote(id) && telegramOut) {
      onconnect()
      return
    }
    if (mode === 'files') positions.set(currentId, list?.scrollTop() ?? 0)
    if (remember && id !== currentId) {
      back = [...back, currentId]
      forward = []
    }
    const known = cachedFolder(id)
    const same = mode === 'files' && id === currentId
    currentId = id
    mode = 'files'
    leaveView()
    if (known) {
      showFolder(id, known)
      loaded = true
    } else if (!same) {
      // What the last folder held must not show up as the content of this one.
      items = unfinished = []
      loaded = false
      if (isRemote(id)) path = pathOf(id)
    }
    const done = load()
    if (same) return done
    const y = restore ? (positions.get(id) ?? 0) : 0
    if (known) {
      await tick()
      list?.scrollTo(y)
      return done
    }
    await done
    await tick()
    if (currentId === id) list?.scrollTo(y)
  }

  // pathOf names the folders above a remote path before the server answered.
  function pathOf(id) {
    const { remote, path: p } = split(id)
    const out = [{ id: rootOf(remote), name: remoteById(remote)?.name ?? '' }]
    let at = ''
    for (const name of p.split('/').filter(Boolean)) {
      at += '/' + name
      out.push({ id: `r${remote}:${at}`, name })
    }
    return out
  }

  // Opens the folder of a file and marks the file there.
  async function reveal({ folderId, nodeId }) {
    await go(folderId)
    selected = new Set([nodeId])
    anchor = nodeId
    await tick()
    list?.show(sorted.findIndex((n) => n.id === nodeId), true)
  }

  function goBack() {
    if (mode !== 'files') {
      go(currentId, { remember: false, restore: true })
      return
    }
    if (!back.length) return
    const id = back.at(-1)
    back = back.slice(0, -1)
    forward = [...forward, currentId]
    go(id, { remember: false, restore: true })
  }

  function goForward() {
    if (mode !== 'files' || !forward.length) return
    const id = forward.at(-1)
    forward = forward.slice(0, -1)
    back = [...back, currentId]
    go(id, { remember: false, restore: true })
  }

  function goUp() {
    if (path.length > 1) go(path.at(-2).id)
  }

  // A storage that was removed takes its folders out of the history, too.
  $effect(() => {
    if (!remotesKnown()) return
    const gone = (id) => isRemote(id) && !remoteById(storageOf(id))
    const closed = gone(currentId) || (!isRemote(currentId) && (!hasTelegram || telegramOut))
    untrack(() => {
      if (back.some(gone)) back = back.filter((id) => !gone(id))
      if (forward.some(gone)) forward = forward.filter((id) => !gone(id))
      if (closed && home !== null) {
        if (mode === 'files' || mode === 'search') go(home, { remember: false })
        else currentId = home
      } else if (closed) {
        items = unfinished = []
        path = []
      }
    })
  })

  // The Android app's back button: close what is open, then walk back.
  $effect(() => onBack(handleBack))

  // Files shared to the Android app from other apps wait here until uploaded.
  let sharedCount = $state(0)
  $effect(() => {
    if (!isApp) return
    const off = onMessage((m) => {
      if (m.type === 'shared') sharedCount = m.count
    })
    tellApp({ type: 'explorer' })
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
    if (conflict) answerConflict('skip')
    else if (editing) editor?.close()
    else if (modal) {
      if (!modal.busy) modal = null
    } else if (menu) menu = null
    else if (navOpen) navOpen = false
    else if (selected.size) selected = new Set()
    else if (mode !== 'files' || back.length) goBack()
    else return false
    return true
  }

  function pickFolderClick() {
    if (isApp) folderInput.accept = 'telex/folder'
    folderInput.click()
  }

  function setMode(next) {
    if (mode === 'files') positions.set(currentId, list?.scrollTop() ?? 0)
    if (PARTS[next]) need(next)
    mode = next
    items = unfinished = []
    loaded = false
    leaveView()
    load()
  }

  function onSearch() {
    clearTimeout(searchTimer)
    searchTimer = setTimeout(
      () => {
        if (query.trim()) {
          if (mode !== 'search') {
            if (mode === 'files') positions.set(currentId, list?.scrollTop() ?? 0)
            mode = 'search'
            items = []
            loaded = false
          }
          selected = new Set()
          load()
        } else if (mode === 'search') {
          go(currentId, { remember: false, restore: true })
        }
      },
      // Other storages have no index, every search walks through their folders.
      isRemote(currentId) ? 450 : 150,
    )
  }

  async function refreshAll() {
    if (hasTelegram) loadFolders().catch(() => {})
    await load()
    if (isRemote(currentId)) refreshStorage(storageOf(currentId))
  }

  async function show(type, node) {
    await need(type)
    modal = { type, node }
  }

  async function edit(node) {
    await need('editor')
    editing = node
  }

  async function openSettings(tab, start) {
    navOpen = false
    await need('settings')
    modal = { type: 'settings', tab, start }
  }

  function open(node) {
    if (mode === 'trash') return
    if (node.isDir) go(node.id)
    else if (!node.remote && editable(node) && node.size <= EDIT_LIMIT) edit(node)
    else if (kindOf(node) === 'pdf') window.open(contentUrl(node, true), '_blank', 'noopener')
    else show('preview', node)
  }

  function pick(e, node) {
    menu = null
    if (!node) {
      selected = new Set()
      return
    }
    if (e.pointerType === 'touch' && !e.ctrlKey && selected.size === 0) {
      open(node)
      return
    }
    const from = e.shiftKey ? sorted.findIndex((n) => n.id === anchor) : -1
    if (from >= 0) {
      const to = sorted.indexOf(node)
      selected = new Set(sorted.slice(Math.min(from, to), Math.max(from, to) + 1).map((n) => n.id))
      return
    }
    if (e.ctrlKey || e.metaKey || e.pointerType === 'touch') {
      const next = new Set(selected)
      next.has(node.id) ? next.delete(node.id) : next.add(node.id)
      selected = next
    } else {
      selected = new Set([node.id])
    }
    anchor = node.id
  }

  const sortBy = (key) => (sort = { key, dir: sort.key === key ? -sort.dir : 1 })

  async function download(nodes = selection) {
    if (nodes.length === 0) return
    await guard(async () => {
      const a = document.createElement('a')
      a.href = await downloadUrl(nodes)
      a.rel = 'noopener'
      a.click()
    })
  }

  function ask(title, label, value, action) {
    modal = { type: 'prompt', title, label, value, action }
  }

  function newTextDocument(parent = currentId) {
    ask('Neues Textdokument', 'Name', 'Notiz.md', async (name) => {
      const node = await post(`/nodes/${parent}/textfile`, { name })
      await load()
      edit(node)
    })
  }

  function newFolder(parent = currentId) {
    ask('Neuer Ordner', 'Name', 'Neuer Ordner', async (name) => {
      await makeFolder(parent, name)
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
      await endShares(node.id)
      await refreshAll()
    })
  }

  function rename(node = single) {
    if (!node) return
    ask('Umbenennen', 'Neuer Name', node.name, async (name) => {
      if (name === node.name) return
      await renameEntry(node.id, name)
      if (node.id === currentId && isRemote(currentId)) await go(rootOf(storageOf(currentId)), { remember: false })
      await refreshAll()
    })
  }

  const count = (n) => `${n} ${n === 1 ? 'Eintrag' : 'Einträge'}`

  async function remove(nodes = selection) {
    if (nodes.length === 0) return
    const ids = nodes.map((n) => n.id)
    const run = async () => {
      await removeEntries(ids)
      if (ids.includes(currentId)) await go(rootOf(storageOf(currentId)), { remember: false })
      await refreshAll()
    }
    // Only Telegram has a trash. Elsewhere the files would be gone at once.
    if (!isRemote(ids[0])) return guard(run)
    const name = remoteById(storageOf(ids[0]))?.name
    modal = {
      type: 'confirm',
      title: 'Endgültig löschen',
      ok: 'Löschen',
      danger: true,
      text: `${nodes.length === 1 ? `„${nodes[0].name}“ wird` : `${count(nodes.length)} werden`} auf „${name}“ gelöscht. Dort gibt es keinen Papierkorb, das lässt sich nicht rückgängig machen.`,
      action: run,
    }
  }

  const keepInClipboard = (move) => selection.length && (clipboard = { ids: selection.map((n) => n.id), move })

  async function sendTo(ids, target, move) {
    ids = ids.filter((id) => id !== target)
    if (ids.length === 0) return
    await guard(async () => {
      const queued = await send(ids, target, move)
      if (queued) await poll()
      else await refreshAll()
    })
  }

  async function paste() {
    if (!clipboard.ids.length || mode !== 'files') return
    const { ids, move } = clipboard
    await sendTo(ids, currentId, move)
    if (move && !error) clipboard = { ids: [], move: false }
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
      text: `${nodes.length === 1 ? `„${nodes[0].name}“ wird` : `${count(nodes.length)} werden`} unwiderruflich gelöscht, auch bei Telegram.`,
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
      text: 'Freigaben, alle Speicher und laufende Übertragungen halten an, bis die Passphrase wieder eingegeben wird.',
      ok: 'Sperren',
      action: async () => {
        await post('/lock')
        onlogout()
      },
    }
  }

  function openMenu(e, entries, options = {}) {
    e.preventDefault()
    e.stopPropagation()
    if (entries.length === 0 || (options.id && menu?.id === options.id)) {
      menu = null
      return
    }
    const button = e.type === 'click' ? e.currentTarget.getBoundingClientRect() : null
    menu = { x: button ? button.left : e.clientX, y: button ? button.bottom + 6 : e.clientY, focus: !!button && e.detail === 0, ...options, entries }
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

  const newEntries = () => [
    { label: 'Neuer Ordner', icon: 'folderPlus', action: () => newFolder() },
    ...(here ? [] : [{ label: 'Neues Textdokument', icon: 'note', action: () => newTextDocument() }]),
  ]
  const newMenu = (e) => openMenu(e, newEntries(), { id: 'new' })

  function columnMenu(e) {
    const entries = COLUMNS.filter((c) => !here || !c.telegram).map((c) => ({ label: labelOf(c, mode === 'trash'), checked: () => prefs.visible.includes(c.key), action: () => toggleColumn(c.key) }))
    openMenu(e, entries, { title: 'Spalten', keep: true, id: 'columns' })
  }

  const checkEntries = (ids, what) => [
    { label: `${what} prüfen`, icon: 'shield', action: () => verifyNodes(ids()) },
    { label: 'Inhalt prüfen (lädt herunter)', icon: 'scan', action: () => verifyNodes(ids(), true) },
  ]

  const shareEntries = (node) => [
    { label: 'Teilen', icon: 'share', action: () => show('share', node) },
    ...(node.shared ? [{ label: 'Freigabe beenden', icon: 'unlink', action: () => endShare(node) }] : []),
  ]

  const pasteEntry = () => (clipboard.ids.length && mode === 'files' ? [{ label: `Einfügen (${clipboard.ids.length})`, icon: 'paste', keys: 'Strg+V', action: paste }] : [])

  function showMenu(e, node) {
    if (node && !selected.has(node.id)) {
      selected = new Set([node.id])
      anchor = node.id
    }
    const many = selected.size > 1
    const title = node ? (many ? `${selected.size} ausgewählt` : node.name) : ''
    let entries = []
    if (mode === 'trash') {
      if (node) {
        entries = [
          { label: 'Wiederherstellen', icon: 'restore', action: () => restore() },
          { sep: true },
          { label: 'Endgültig löschen', icon: 'trash', danger: true, keys: 'Entf', action: () => purge() },
        ]
      }
    } else if (node) {
      const ids = () => selection.map((n) => n.id)
      entries = [
        ...(many ? [] : [{ label: 'Öffnen', icon: node.isDir ? 'folder' : 'open', keys: 'Enter', action: () => open(node), bold: true }]),
        ...(!many && mode === 'search' ? [{ label: 'Im Ordner anzeigen', icon: 'folder', action: () => reveal({ folderId: node.parentId, nodeId: node.id }) }] : []),
        ...(!many && !node.remote && editable(node) ? [{ label: 'Bearbeiten', icon: 'note', action: () => edit(node) }] : []),
        { label: many || node.isDir ? 'Als ZIP herunterladen' : 'Herunterladen', icon: 'download', action: () => download() },
        ...(many ? [] : shareEntries(node)),
        { sep: true },
        { label: 'Kopieren', icon: 'copy', keys: 'Strg+C', action: () => keepInClipboard(false) },
        { label: 'Ausschneiden', icon: 'cut', keys: 'Strg+X', action: () => keepInClipboard(true) },
        ...(many ? [] : [{ label: 'Umbenennen', icon: 'rename', keys: 'F2', action: () => rename(node) }]),
        { sep: true },
        ...(node.remote ? [] : checkEntries(ids, many ? 'Auswahl' : node.isDir ? 'Ordner' : 'Datei')),
        ...(many ? [] : [{ label: 'Eigenschaften', icon: 'info', action: () => show('props', node) }]),
        ...(node.remote && many ? [] : [{ sep: true }]),
        { label: 'Löschen', icon: 'trash', danger: true, keys: 'Entf', action: () => remove() },
      ]
    } else if (mode === 'files' && !homeless) {
      entries = [
        ...newEntries(),
        { label: 'Dateien hochladen', icon: 'upload', action: () => fileInput.click() },
        { label: 'Ordner hochladen', icon: 'folder', action: pickFolderClick },
        ...pasteEntry(),
        { sep: true },
        ...(here ? [] : [...checkEntries(() => [currentId], 'Ordner'), { sep: true }]),
        { label: 'Aktualisieren', icon: 'refresh', keys: 'F5', action: refreshAll },
      ]
    }
    openMenu(e, entries, { title })
  }

  function treeMenu(e, row) {
    const { id, node } = row
    const remote = storageOf(id)
    const named = { ...node, remote: remote || undefined }
    if (row.storage && !remote && telegramOut) {
      openMenu(e, [{ label: 'Mit Telegram verbinden', icon: 'plane', action: onconnect }], { title: 'Telegram' })
      return
    }
    const entries = [
      { label: 'Öffnen', icon: 'folder', bold: true, action: () => go(id) },
      { label: 'Neuer Ordner', icon: 'folderPlus', action: () => newFolder(id) },
      ...(clipboard.ids.length ? [{ label: `Hier einfügen (${clipboard.ids.length})`, icon: 'paste', action: async () => { await go(id); await paste() } }] : []),
      { label: 'Als ZIP herunterladen', icon: 'download', action: () => download([named]) },
      ...(row.storage ? [] : shareEntries(named)),
      { sep: true },
      ...(row.storage ? [] : [{ label: 'Umbenennen', icon: 'rename', action: () => rename(named) }]),
      ...(remote ? [] : checkEntries(() => [id], 'Ordner')),
      { label: 'Eigenschaften', icon: 'info', action: () => show('props', named) },
      ...(row.storage ? [{ label: 'Speicher einrichten', icon: 'settings', action: () => (remote ? openSettings('storages', { edit: remote }) : openSettings('telegram')) }] : []),
      ...(row.storage ? [] : [{ sep: true }, { label: 'Löschen', icon: 'trash', danger: true, action: () => remove([named]) }]),
    ]
    openMenu(e, entries, { title: node.name })
  }

  function onKey(e) {
    if (modal || conflict || editing || e.target.closest?.('input, select, textarea, dialog')) return
    if (menu) {
      menuView?.key(e)
      return
    }
    const ctrl = e.ctrlKey || e.metaKey
    if (e.altKey) {
      if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return
      e.preventDefault()
      e.key === 'ArrowLeft' ? goBack() : goForward()
    } else if (e.key === 'Delete') {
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
    } else if (ctrl && e.key === 'c' && canEdit && !getSelection()?.toString()) {
      keepInClipboard(false)
    } else if (ctrl && e.key === 'x' && canEdit) {
      keepInClipboard(true)
    } else if (ctrl && e.key === 'v') {
      paste()
    } else if (e.key === 'Escape') {
      selected = new Set()
      clipboard = { ids: [], move: false }
    } else if (!ctrl && listed && sorted.length) {
      const moves = { ArrowDown: perRow, ArrowUp: -perRow, Home: -Infinity, End: Infinity, ...(view === 'icons' ? { ArrowLeft: -1, ArrowRight: 1 } : {}) }
      if (!(e.key in moves)) return
      e.preventDefault()
      const at = sorted.findIndex((n) => n.id === cursor)
      const next = at < 0 ? 0 : Math.max(0, Math.min(sorted.length - 1, at + moves[e.key]))
      const from = sorted.findIndex((n) => n.id === anchor)
      cursor = sorted[next].id
      if (e.shiftKey && from >= 0) {
        selected = new Set(sorted.slice(Math.min(from, next), Math.max(from, next) + 1).map((n) => n.id))
      } else {
        selected = new Set([cursor])
        anchor = cursor
      }
      list?.show(next)
    }
  }
  // The arrow keys go on from the last file that was clicked or reached.
  let cursor = null
  $effect(() => {
    cursor = anchor
  })

  // What is dragged within the page. The browser hides it until it is dropped.
  let dragged = []

  function onDragStart(e, node) {
    dragged = selected.has(node.id) ? [...selected] : [node.id]
    e.dataTransfer.setData('application/x-telex-nodes', JSON.stringify(dragged))
    e.dataTransfer.effectAllowed = 'copyMove'
  }

  const hasFiles = (e) => [...e.dataTransfer.types].includes('Files')
  // Within a storage files move, unless Ctrl is held. To another one they are copied.
  const moves = (e, ids, target) => (e.ctrlKey || e.metaKey ? false : e.shiftKey || storageOf(ids[0]) === storageOf(target))

  function canDrop(e, target) {
    if (hasFiles(e)) {
      e.preventDefault()
      e.stopPropagation()
      e.dataTransfer.dropEffect = 'copy'
      return true
    }
    if (!e.dataTransfer.types.includes('application/x-telex-nodes') || !dragged.length || dragged.includes(target)) return false
    e.preventDefault()
    e.dataTransfer.dropEffect = moves(e, dragged, target) ? 'move' : 'copy'
    return true
  }

  async function dropOn(e, target) {
    e.preventDefault()
    e.stopPropagation()
    dragging = false
    if (hasFiles(e)) {
      await guard(() => addDropped(e.dataTransfer, target, encrypt))
      await refreshAll()
      return
    }
    const raw = e.dataTransfer.getData('application/x-telex-nodes')
    if (!raw) return
    const ids = JSON.parse(raw)
    await sendTo(ids, target, moves(e, ids, target))
  }

  // Next to the file list a dropped file would replace the page and stop uploads.
  function catchFiles(e) {
    if (e.defaultPrevented || !e.dataTransfer || !hasFiles(e) || e.target.closest?.('.cm-editor, input[type="file"]')) return
    e.preventDefault()
    e.dataTransfer.dropEffect = 'none'
  }

  function pickFiles(e) {
    for (const f of e.target.files) enqueue(f, currentId, encrypt)
    e.target.value = ''
  }

  function pickResume(e) {
    const [file] = e.target.files
    e.target.value = ''
    if (file) guard(() => resume(file, resumeTarget))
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
    const files = [...e.target.files]
    e.target.value = ''
    await guard(() => addFolderInput(files, currentId, encrypt))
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
  uploads.resolveConflict = (name, parentId) => {
    const answer = conflictChain.then(() => new Promise((resolve) => (conflict = { name, remote: isRemote(parentId), resolve })))
    conflictChain = answer.catch(() => {})
    return answer
  }
  // Also for uploads into subfolders: the sizes shown here include them.
  uploads.onDone = (parentId) => {
    if (mode === 'files' && storageOf(parentId) === storageOf(currentId)) reloadSoon()
  }

  let lastJobs = 0
  let lastVerified = -1
  function gotVerify(check) {
    verify = check
    if (lastVerified !== -1 && check.done !== lastVerified) reloadSoon()
    lastVerified = check.done
  }
  function gotJobs(jobs) {
    syncJobs(jobs)
    if (jobs.length !== lastJobs) reloadSoon()
    lastJobs = jobs.length
  }
  function gotRemotes(next) {
    const changed = setRemotes(next)
    if (changed.includes(here)) reloadSoon()
  }

  // Without the event stream everything is polled.
  async function poll() {
    const get = (p) => api(p).catch(() => null)
    const [jobs, check, st, moving, storages] = await Promise.all([get('/jobs'), get('/verify'), get('/stats'), get('/transfers'), get('/remotes')])
    if (st) stats = st
    if (check) gotVerify(check)
    if (jobs) gotJobs(jobs)
    if (moving) syncTransfers(moving)
    if (storages) gotRemotes(storages)
  }

  // Changes from elsewhere (another tab, the app, SFTP) reload the folder, a
  // little delayed so that a burst of changes loads once.
  let reloadTimer = 0
  function reloadSoon() {
    if (reloadTimer) return
    reloadTimer = setTimeout(() => {
      reloadTimer = 0
      load()
    }, 250)
  }
  let treeTimer = 0
  function filesChanged() {
    if (!here || mode === 'shares') reloadSoon()
    if (treeTimer || !hasTelegram) return
    treeTimer = setTimeout(() => {
      treeTimer = 0
      loadFolders().catch(() => {})
    }, 300)
  }

  // The Android app opens its admin pages as #settings, #logs or #shares.
  // Untracked, or every later change of the view would run this again.
  $effect(() =>
    untrack(() => {
      if (hasTelegram) loadFolders().catch((err) => (error = err.message))
      loadRemotes().catch((err) => (error = err.message))
      const hash = location.hash.slice(1)
      if (hash === 'settings') openSettings()
      if (hash === 'logs' || hash === 'shares') setMode(hash)
      else if (hasTelegram && !telegramOut) load()
      if (!live()) poll()
    }),
  )

  $effect(() => {
    const offs = [
      on('stats', (st) => (stats = st)),
      on('verify', gotVerify),
      on('jobs', gotJobs),
      on('transfers', syncTransfers),
      on('remotes', gotRemotes),
      on('files', filesChanged),
      on('open', filesChanged),
    ]
    const timer = setInterval(() => {
      if (!live()) return poll()
      // Something small can be done before this page or the event stream ever
      // saw it on its way, so no event would finish it.
      if (uploads.items.some((i) => i.state === 'server' && i.nodeId && !i.job)) api('/jobs').then(gotJobs, () => {})
      if (transfers().length || uploads.items.some((i) => i.state === 'server' && i.transferId)) api('/transfers').then(syncTransfers, () => {})
    }, 2000)
    return () => {
      offs.forEach((off) => off())
      clearInterval(timer)
      clearTimeout(reloadTimer)
      clearTimeout(treeTimer)
      reloadTimer = treeTimer = 0
    }
  })

  const shareClosed = () => {
    modal = null
    load()
  }

  const pendingTotal = $derived(uploads.items.filter((i) => ['queued', 'running', 'server'].includes(i.state)).length + transfers().filter((t) => !t.upload && t.state === 'pending').length)
  const NAMES = { trash: 'Papierkorb', shares: 'Freigaben', logs: 'Protokoll' }
</script>

<svelte:window
  onkeydown={onKey}
  onclick={() => (menu = null)}
  onpointerdowncapture={(e) => { if (menu && !e.target.closest?.('.menu, [aria-haspopup]')) menu = null }}
  onmouseup={(e) => { if (e.button === 3 || e.button === 4) { e.preventDefault(); e.button === 3 ? goBack() : goForward() } }}
  ondragover={catchFiles}
  ondrop={catchFiles}
/>

{#snippet uploadActions(row)}
  <span class="tmp-actions">
    {#if row.item?.state === 'error'}<button class="icon" title="Wiederholen" aria-label="Wiederholen" onclick={() => retryUpload(row.item)}><Icon name="restore" size={16} /></button>{/if}
    {#if !row.item}<button class="secondary" title="Die Datei noch einmal auswählen, der Upload läuft dort weiter" onclick={() => chooseResume(row.upload)}>Fortsetzen</button>{/if}
    <button class="icon" title="Upload verwerfen" aria-label="Upload verwerfen" onclick={() => discardUpload(row)}><Icon name="close" size={15} /></button>
  </span>
{/snippet}

{#snippet act(icon, label, action, options = {})}
  <button class="act" class:danger={options.danger} title={options.keys ? `${label} (${options.keys})` : label} aria-label={label} disabled={options.disabled} onclick={action}><Icon name={icon} size={17} /><span>{label}</span></button>
{/snippet}

<input type="file" hidden bind:this={resumeInput} onchange={pickResume} />
<input type="file" multiple hidden bind:this={fileInput} onchange={pickFiles} />
<input type="file" webkitdirectory hidden bind:this={folderInput} onchange={pickFolder} />

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="app" oncontextmenu={(e) => { if (!e.target.closest('input, textarea')) e.preventDefault() }}>
  <Sidebar
    bind:open={navOpen}
    {app}
    {storages}
    {currentId}
    {mode}
    {stats}
    hasTrash={hasTelegram}
    onmode={setMode}
    onsettings={() => openSettings()}
    onadd={() => openSettings('storages', { add: true })}
    onlock={lockVault}
    onlogout={logout}
    onnavigate={go}
    oncontext={treeMenu}
    candrop={canDrop}
    ondrop={dropOn}
  />

  <div class="main">
    <div class="address">
      <button class="icon only-narrow" aria-label="Menü" aria-expanded={navOpen} onclick={() => (navOpen = true)}><Icon name="menu" /></button>
      <div class="steps">
        <button class="icon" aria-label="Zurück" title="Zurück (Alt+←)" disabled={mode === 'files' && !back.length} onclick={goBack}><Icon name="back" /></button>
        <button class="icon forward" aria-label="Vorwärts" title="Vorwärts (Alt+→)" disabled={mode !== 'files' || !forward.length} onclick={goForward}><Icon name="forward" /></button>
        <button class="icon" aria-label="Übergeordneter Ordner" title="Übergeordneter Ordner (Rücktaste)" disabled={mode !== 'files' || path.length < 2} onclick={goUp}><Icon name="up" /></button>
      </div>
      <nav class="crumbs" aria-label="Pfad">
        {#if mode === 'search'}
          <span class="crumb static">Suche nach „{query}“ {here && path.length > 1 ? `in „${path.at(-1).name}“` : `auf „${storage?.name ?? ''}“`}</span>
        {:else if mode !== 'files'}
          <span class="crumb static">{NAMES[mode]}</span>
        {:else if homeless}
          <span class="crumb static">Speicher</span>
        {:else}
          {#each path as part, i (part.id)}
            {#if i > 0}<Icon name="chevron" size={12} />{/if}
            <button class="crumb" class:here={i === path.length - 1} onclick={() => go(part.id)} ondragover={(e) => canDrop(e, part.id)} ondrop={(e) => dropOn(e, part.id)}>
              {#if i === 0 && storage}<Icon name={KINDS[storage.kind].icon} size={15} />{/if}<span>{part.name || 'Telegram'}</span>
            </button>
          {/each}
        {/if}
        <span class="grow"></span>
        <button class="icon reload" class:busy={slow} aria-label="Aktualisieren" title="Aktualisieren (F5)" onclick={refreshAll}><Icon name="refresh" size={16} /></button>
      </nav>
      <label class="search">
        <Icon name="search" size={16} />
        <input type="search" placeholder="Suchen" title={storage ? `Sucht auf „${storage.name}“${here && path.length > 1 ? ' in diesem Ordner' : ''}` : undefined} aria-label="Suchen" bind:value={query} oninput={onSearch} />
      </label>
    </div>

    {#if listed && !homeless}
      <div class="toolbar" class:picked={selection.length} role="toolbar" aria-label="Aktionen">
        {#if mode === 'files'}
          <div class="create">
            <button class="primary" onclick={uploadMenu} aria-haspopup="menu" aria-expanded={menu?.id === 'upload'}><Icon name="upload" size={17} />Hochladen<Icon name="down" size={13} /></button>
            <button class="secondary" onclick={newMenu} aria-haspopup="menu" aria-expanded={menu?.id === 'new'}><Icon name="plus" size={17} />Neu<Icon name="down" size={13} /></button>
            {#if !here}
              <button
                class="act mode"
                class:plain={!encrypt}
                title="{encrypt ? 'Verschlüsselt' : 'Unverschlüsselt'}: gilt für die nächsten Uploads in diesen Ordner"
                aria-label="Uploads verschlüsseln"
                aria-pressed={encrypt}
                onclick={() => (encrypt = !encrypt)}
              >
                <Icon name={encrypt ? 'lock' : 'unlock'} size={17} /><span>{encrypt ? 'Verschlüsselt' : 'Unverschlüsselt'}</span>
              </button>
            {/if}
          </div>
        {/if}
        {#if selection.length}
          <div class="selection" role="group" aria-label="Auswahl">
            <button class="act count" title="Auswahl aufheben (Esc)" aria-label="Auswahl aufheben" onclick={() => (selected = new Set())}><Icon name="close" size={15} /><b>{selection.length}</b></button>
            {#if mode === 'trash'}
              {@render act('restore', 'Wiederherstellen', () => restore())}
              {@render act('trash', 'Endgültig löschen', () => purge(), { keys: 'Entf', danger: true })}
            {:else}
              {@render act('download', 'Herunterladen', () => download())}
              {#if single}
                {@render act('share', 'Teilen', () => show('share', single))}
                {@render act('rename', 'Umbenennen', () => rename(), { keys: 'F2' })}
              {/if}
              {@render act('copy', 'Kopieren', () => keepInClipboard(false), { keys: 'Strg+C' })}
              {@render act('cut', 'Ausschneiden', () => keepInClipboard(true), { keys: 'Strg+X' })}
              {@render act('trash', 'Löschen', () => remove(), { keys: 'Entf', danger: true })}
            {/if}
          </div>
        {/if}
        {#if clipboard.ids.length && mode === 'files'}
          <button class="secondary" title="Strg+V" onclick={paste}><Icon name="paste" size={17} />Einfügen ({clipboard.ids.length})</button>
        {/if}
        {#if mode === 'trash' && items.length && !selection.length}
          {@render act('trash', 'Papierkorb leeren', () => purge(items), { danger: true })}
        {/if}
        <span class="grow"></span>
        {#if view === 'details'}
          <button class="icon cols" aria-label="Spalten auswählen" title="Spalten auswählen" aria-haspopup="menu" aria-expanded={menu?.id === 'columns'} onclick={columnMenu}><Icon name="columns" /></button>
        {/if}
        <button class="icon" aria-label={view === 'details' ? 'Große Symbole' : 'Details'} title={view === 'details' ? 'Große Symbole' : 'Details'} onclick={() => setView(view === 'details' ? 'icons' : 'details')}><Icon name={view === 'details' ? 'grid' : 'list'} /></button>
      </div>
    {/if}

    {#if sharedCount && mode === 'files' && !homeless}
      <div class="banner" role="status">
        <span>{sharedCount === 1 ? '1 geteilte Datei' : `${sharedCount} geteilte Dateien`} in diesen Ordner hochladen?</span>
        <button class="primary" onclick={uploadShared}>Hochladen</button>
        <button class="secondary" onclick={() => tellApp({ type: 'sharedDrop' })}>Verwerfen</button>
      </div>
    {/if}

    {#if error}
      <div class="banner error" role="alert">
        <span>{error}</span>
        <button class="icon" aria-label="Meldung schließen" onclick={() => (error = '')}><Icon name="close" size={14} /></button>
      </div>
    {/if}
    {#if mode === 'search' && partial && loaded}
      <div class="banner" role="status"><span>Die Suche war nicht vollständig, es kann weitere Treffer geben. Öffne einen Unterordner oder suche genauer.</span></div>
    {/if}

    <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
    <main
      class="pane"
      aria-label="Dateien"
      aria-busy={slow}
      ondragover={(e) => { if (hasFiles(e) && mode === 'files' && !homeless && !e.defaultPrevented) { e.preventDefault(); dragging = true } else dragging = false }}
      ondragleave={(e) => { if (!e.currentTarget.contains(e.relatedTarget)) dragging = false }}
      ondrop={(e) => { if (mode === 'files' && !homeless) dropOn(e, currentId) }}
    >
      {#if mode === 'shares'}
        <div class="page">{#if parts.shares}<parts.shares {version} onreveal={reveal} onerror={(m) => (error = m)} />{/if}</div>
      {:else if mode === 'logs'}
        <div class="page">{#if parts.logs}<parts.logs {version} onerror={(m) => (error = m)} />{/if}</div>
      {:else if homeless}
        <div class="empty welcome">
          <Icon name="storage" size={44} />
          <p>Noch kein Speicher verbunden</p>
          <small>Verbinde einen SFTP-, FTP- oder WebDAV-Server{telegramOut ? ' oder dein Telegram-Konto' : ''}, um loszulegen.</small>
          <div class="starts">
            <button class="primary" onclick={() => openSettings('storages', { add: true })}><Icon name="plus" size={17} />Speicher hinzufügen</button>
            {#if telegramOut}<button class="secondary" onclick={onconnect}><Icon name="plane" size={17} />Mit Telegram verbinden</button>{/if}
          </div>
        </div>
      {:else if items.length === 0 && unfinishedRows.length === 0}
        <!-- svelte-ignore a11y_no_static_element_interactions -->
        <div class="empty" oncontextmenu={(e) => showMenu(e, null)}>
          {#if !loaded}
            {#if slow}<p class="quiet">{mode === 'search' ? 'Wird gesucht …' : 'Wird geladen …'}</p>{/if}
          {:else if loadFailed && error}
            <Icon name={storage ? KINDS[storage.kind].icon : 'folder'} size={40} />
            <p>Der Inhalt ist gerade nicht erreichbar.</p>
            <button class="secondary" onclick={refreshAll}><Icon name="refresh" size={16} />Erneut versuchen</button>
          {:else if mode === 'trash'}
            <Icon name="trash" size={40} />
            <p>Der Papierkorb ist leer.</p>
          {:else if mode === 'search'}
            <Icon name="search" size={40} />
            <p>Keine Treffer.</p>
          {:else}
            <Icon name="folder" size={40} />
            <p>Dieser Ordner ist leer.</p>
            <small>Dateien hierher ziehen oder über „Hochladen“ auswählen.</small>
          {/if}
        </div>
      {:else}
        <FileList
          bind:this={list}
          bind:perRow
          nodes={sorted}
          pending={unfinishedRows}
          {view}
          {sort}
          {selected}
          cut={cutIds}
          telegram={!here}
          trash={mode === 'trash'}
          draggable={canEdit}
          onsort={sortBy}
          onpick={pick}
          onopen={open}
          onmenu={showMenu}
          oncolumns={columnMenu}
          ondragstart={onDragStart}
          candrop={canDrop}
          ondropon={dropOn}
          pendingText={rowState}
          pendingActions={uploadActions}
        />
      {/if}
      {#if slow && items.length}<div class="loading"></div>{/if}
      {#if dragging}
        <div class="dropzone"><Icon name="upload" size={36} /><p>Hier ablegen{here ? '' : encrypt ? ', wird verschlüsselt' : ', wird NICHT verschlüsselt'}</p></div>
      {/if}
    </main>

    <footer class="status">
      {#if listed && !homeless}
        <span>{items.length.toLocaleString('de-DE')} {items.length === 1 ? 'Element' : 'Elemente'}</span>
      {/if}
      {#if selection.length}
        <span class="picked-count">{selection.length} ausgewählt{totalSize ? `, ${formatSize(totalSize)}` : ''}</span>
      {/if}
      <span class="grow"></span>
      {#if stats && hasTelegram && !here}
        {#if stats.corrupted}<span class="alarm">{stats.corrupted} beschädigt</span>{/if}
        <span
          class="stats"
          title="Ordner: {stats.folders} · Verschlüsselt: {stats.encrypted} · Unverschlüsselt: {stats.plain} · Nicht geprüft: {stats.unverified} · Segmente: {stats.segments} · Bei Telegram belegt: {formatSize(stats.stored)} · Papierkorb: {stats.trashFiles} Dateien, {formatSize(stats.trashSize)} · Letzter Upload: {stats.lastUpload ? formatDate(stats.lastUpload) : 'noch keiner'}"
        >{stats.files.toLocaleString('de-DE')} Dateien, {formatSize(stats.size)}</span>
        {#if stats.speed && !telegramOut}<SpeedControl speed={stats.speed} onchange={poll} onerror={(msg) => (error = msg)} />{/if}
      {/if}
      <span class="sync" class:busy={pendingTotal} class:bad={here && storage?.error} title={here ? storage?.error : app.telegram?.user}>
        {pendingTotal ? `${pendingTotal} Übertragung${pendingTotal === 1 ? '' : 'en'} aktiv` : here && storage?.error ? 'Nicht erreichbar' : 'Bereit'}
      </span>
    </footer>
  </div>
</div>

<UploadPanel {verify} {storages} onverifychange={poll} onerror={(msg) => (error = msg)} />

{#if menu}
  {#key menu}
    <Menu bind:this={menuView} {menu} onclose={() => (menu = null)} />
  {/key}
{/if}

{#if editing && parts.editor}
  {#key editing.id}
    <parts.editor bind:this={editor} node={editing} onclose={() => (editing = null)} onsaved={() => load()} onopen={(n) => { load(); editing = n }} />
  {/key}
{/if}

{#if modal?.type === 'prompt'}
  <Dialog title={modal.title} onclose={() => (modal = null)}>
    <form class="form" onsubmit={(e) => { e.preventDefault(); submitModal(new FormData(e.target).get('value')) }}>
      <!-- svelte-ignore a11y_autofocus -->
      <label>{modal.label}<input name="value" value={modal.value} required autofocus autocomplete="off" onfocus={(e) => { const dot = e.target.value.lastIndexOf('.'); e.target.setSelectionRange(0, dot > 0 ? dot : e.target.value.length) }} /></label>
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
{:else if modal?.type === 'preview' && parts.preview}
  <parts.preview node={modal.node} onclose={() => (modal = null)} ondownload={() => download([modal.node])} />
{:else if modal?.type === 'share' && parts.share}
  <parts.share node={modal.node} onclose={shareClosed} />
{:else if modal?.type === 'props' && parts.props}
  <parts.props node={modal.node} onclose={() => (modal = null)} onchange={refreshAll} />
{:else if modal?.type === 'settings' && parts.settings}
  <parts.settings {app} tab={modal.tab} start={modal.start} {onconnect} onopen={(id) => { modal = null; go(id) }} onclose={() => (modal = null)} />
{/if}

{#if conflict}
  {#key conflict}
    <Dialog title="Datei existiert bereits" onclose={() => answerConflict('skip')}>
      <p>„{conflict.name}“ ist in diesem Ordner schon vorhanden. {conflict.remote ? 'Beim Ersetzen wird die alte Version überschrieben.' : 'Die alte Version wandert beim Ersetzen in den Papierkorb.'}</p>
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
  .main {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    container: main / inline-size;
  }

  /* Path and search */
  .address {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 9px 12px 0;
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
    gap: 1px;
    padding: 0 2px 0 5px;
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
    display: inline-flex;
    align-items: center;
    gap: 7px;
    min-width: 0;
    height: 28px;
    padding: 0 8px;
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    color: var(--muted);
    white-space: nowrap;
    cursor: pointer;
  }
  .crumb :global(svg) {
    flex: none;
  }
  .crumb span,
  .crumb.static {
    overflow: hidden;
    text-overflow: ellipsis;
  }
  button.crumb:hover {
    background: var(--hover);
    color: var(--text);
  }
  .crumb:focus-visible {
    outline-offset: -2px;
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
    display: block;
    line-height: 28px;
    cursor: default;
  }
  .reload {
    width: 32px;
    height: 32px;
    color: var(--muted);
  }
  .reload.busy :global(svg) {
    animation: turn 0.9s linear infinite;
  }
  @keyframes turn {
    to {
      transform: rotate(360deg);
    }
  }
  .search {
    position: relative;
    width: 250px;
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

  /* Actions */
  .toolbar {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 8px 12px 9px;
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
    height: 34px;
    padding: 0 12px;
    gap: 7px;
  }
  .create,
  .selection {
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .selection {
    gap: 1px;
  }
  .create + .selection {
    padding-left: 8px;
    border-left: 1px solid var(--line-strong);
  }
  .act {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    height: 34px;
    padding: 0 10px;
    border: 0;
    border-radius: var(--radius);
    background: none;
    font-weight: 500;
    white-space: nowrap;
    cursor: pointer;
  }
  .act:hover {
    background: var(--hover);
  }
  .act:focus-visible {
    outline-offset: -2px;
  }
  .act > :global(svg) {
    color: var(--muted);
  }
  .act.danger,
  .act.danger > :global(svg) {
    color: var(--danger);
  }
  .act.count,
  .act.count > :global(svg) {
    color: var(--accent);
  }
  .act.mode > :global(svg) {
    color: var(--accent);
  }
  .act.mode.plain,
  .act.mode.plain > :global(svg) {
    color: var(--warning-text);
  }
  .toolbar .icon {
    width: 34px;
    height: 34px;
    color: var(--muted);
  }
  .toolbar .icon + .icon {
    margin-left: -6px;
  }

  .banner {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px;
    margin: 0 12px 9px;
    padding: 5px 6px 5px 14px;
    border: 1px solid var(--selected-line);
    border-radius: var(--radius);
    background: var(--selected);
    flex: none;
  }
  .banner span {
    flex: 1 1 200px;
    padding: 4px 0;
    overflow-wrap: anywhere;
  }
  .address + .banner {
    margin-top: 9px;
  }
  .error {
    flex-wrap: nowrap;
    border-color: var(--danger);
    background: color-mix(in srgb, var(--danger) 12%, var(--surface));
  }

  /* Files */
  .pane {
    flex: 1;
    min-height: 0;
    position: relative;
    margin: 0 12px;
    border: 1px solid var(--line-strong);
    border-radius: var(--radius-l);
    background: var(--surface);
    overflow: hidden;
  }
  .address + .pane {
    margin-top: 9px;
  }
  .page {
    height: 100%;
    overflow: auto;
  }
  .loading {
    position: absolute;
    inset: 0 0 auto;
    z-index: 4;
    height: 2px;
    background: linear-gradient(90deg, transparent, var(--accent), transparent) 0 0 / 40% 100% no-repeat;
    animation: slide 1s linear infinite;
  }
  @keyframes slide {
    from {
      background-position-x: -70%;
    }
    to {
      background-position-x: 170%;
    }
  }
  .empty {
    height: 100%;
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 6px;
    padding: 16px;
    text-align: center;
    color: var(--muted);
  }
  .empty p {
    margin: 4px 0 0;
    color: var(--text);
    font-size: 16px;
    font-weight: 600;
  }
  .empty p.quiet {
    color: var(--muted);
    font-size: 14px;
    font-weight: 400;
  }
  .empty small {
    max-width: 46ch;
    font-size: 13.5px;
  }
  .empty button {
    margin-top: 10px;
  }
  .starts {
    display: flex;
    flex-wrap: wrap;
    justify-content: center;
    gap: 8px;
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
  .tmp-actions {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    margin-left: auto;
    flex: none;
  }
  .tmp-actions button {
    height: 28px;
  }
  .tmp-actions .icon {
    width: 28px;
  }
  .tmp-actions .secondary {
    padding: 0 9px;
    font-size: 13px;
  }

  /* Status */
  .status {
    display: flex;
    align-items: center;
    gap: 16px;
    height: 34px;
    padding: 0 16px;
    font-size: 12.5px;
    color: var(--muted);
    white-space: nowrap;
    flex: none;
  }
  .picked-count {
    color: var(--accent);
    font-weight: 600;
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
  .sync.bad::before {
    background: var(--danger);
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

  @container main (max-width: 1180px) {
    .toolbar.picked .act:not(.count) span {
      display: none;
    }
  }
  @container main (max-width: 820px) {
    .search {
      width: 190px;
    }
    /* With a selection its actions take the place of the ones for new files. */
    .toolbar.picked .create {
      display: none;
    }
    .create + .selection {
      padding-left: 0;
      border: 0;
    }
  }
  @container main (max-width: 640px) {
    .create .act span,
    .stats,
    .picked-count ~ .sync {
      display: none;
    }
  }
  @media (max-width: 760px) {
    .only-narrow {
      display: inline-grid !important;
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
    .forward,
    .toolbar .cols {
      display: none;
    }
    .toolbar {
      padding: 8px;
    }
    .pane {
      margin: 0 8px;
      border-radius: var(--radius);
    }
    .banner {
      margin: 0 8px 8px;
    }
    .status {
      gap: 10px;
      padding: 0 12px;
    }
  }
  /* Phones and tablets: finger-sized targets. */
  @media (pointer: coarse) {
    .crumb {
      height: 40px;
    }
    .crumb.static {
      line-height: 40px;
    }
    .toolbar .primary,
    .toolbar .secondary,
    .toolbar .icon,
    .act {
      height: 44px;
      min-width: 44px;
      justify-content: center;
    }
    .reload,
    .tmp-actions .icon {
      width: 40px;
      height: 40px;
    }
    .tmp-actions button {
      height: 40px;
    }
    .status {
      height: 44px;
      font-size: 13px;
    }
  }
</style>
