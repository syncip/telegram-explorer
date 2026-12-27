// What the sidebar shows: all storages with their folders. The folders of the
// Telegram storage come in one go, the ones of other storages when they are
// opened.
import { compareNames, request, ROOT } from './api.js'
import { cachedFolder, fetchFolder, isRemote, rootOf, storageOf, watchFolders } from './places.js'

const KEY = 'telex-tree'

function readOpen() {
  try {
    const list = JSON.parse(localStorage.getItem(KEY))
    if (Array.isArray(list)) return new Set(list)
  } catch {}
  return new Set([ROOT])
}

let open = $state.raw(readOpen())
let local = $state.raw(new Map()) // parent -> folders on Telegram
let distant = $state.raw(new Map()) // id -> folders on other storages
let failed = $state.raw(new Map())
const loading = new Set()

const byName = (a, b) => compareNames(a.name, b.name)

function setOpen(next) {
  open = next
  try {
    localStorage.setItem(KEY, JSON.stringify([...next].slice(-500)))
  } catch {}
}

let lastText = ''
export async function loadFolders() {
  const text = await request('/folders')
  if (text === lastText) return
  lastText = text
  const next = new Map()
  for (const f of JSON.parse(text)) {
    f.isDir = true
    const list = next.get(f.parentId)
    list ? list.push(f) : next.set(f.parentId, [f])
  }
  for (const list of next.values()) list.sort(byName)
  local = next
}

function keepDistant(id, data) {
  if (!isRemote(id)) return
  distant = new Map(distant).set(id, data.children.filter((n) => n.isDir).sort(byName))
  if (failed.has(id)) {
    failed = new Map(failed)
    failed.delete(id)
  }
}
watchFolders(keepDistant)

async function loadDistant(id) {
  if (loading.has(id)) return
  loading.add(id)
  try {
    keepDistant(id, await fetchFolder(id))
  } catch (err) {
    failed = new Map(failed).set(id, err.message)
  }
  loading.delete(id)
}

export function toggle(id, on = !open.has(id)) {
  if (on === open.has(id)) return
  const next = new Set(open)
  on ? next.add(id) : next.delete(id)
  setOpen(next)
  if (on && isRemote(id)) {
    const known = cachedFolder(id)
    known ? keepDistant(id, known) : loadDistant(id)
  }
}

// reveal opens the folders above a path, so that its last one is in view.
export function reveal(path) {
  const above = path.slice(0, -1).map((n) => n.id).filter((id) => !open.has(id))
  if (above.length === 0) return
  setOpen(new Set([...open, ...above]))
  for (const id of above) if (isRemote(id) && !distant.has(id)) loadDistant(id)
}

// refreshStorage reads the open folders of a storage again.
export async function refreshStorage(remote) {
  for (const id of [...open]) {
    if (isRemote(id) && storageOf(id) === remote) await loadDistant(id)
  }
}

export function forget(remote) {
  setOpen(new Set([...open].filter((id) => !isRemote(id) || storageOf(id) !== remote)))
  distant = new Map([...distant].filter(([id]) => storageOf(id) !== remote))
}

// loadOpen fetches what was open when the page was last used.
export function loadOpen(remotes) {
  for (const r of remotes) if (open.has(rootOf(r.id)) && !distant.has(rootOf(r.id))) refreshStorage(r.id)
}

// treeRows lists the visible rows from top to bottom.
export function treeRows(storages) {
  const rows = []
  const walk = (id, depth) => {
    for (const node of (isRemote(id) ? distant : local).get(id) ?? []) {
      const kids = (isRemote(id) ? distant : local).get(node.id)
      const isOpen = open.has(node.id)
      rows.push({ id: node.id, node, depth, open: isOpen, leaf: isRemote(id) ? kids?.length === 0 || !!node.link : !kids, failed: failed.get(node.id) })
      if (isOpen) walk(node.id, depth + 1)
    }
  }
  for (const storage of storages) {
    const id = rootOf(storage.id)
    const isOpen = open.has(id)
    rows.push({ id, node: { id, isDir: true, name: storage.name }, storage, depth: 0, open: isOpen, leaf: (isRemote(id) ? distant.get(id)?.length === 0 : !local.get(id)), failed: storage.error || failed.get(id) })
    if (isOpen) walk(id, 1)
  }
  return rows
}
