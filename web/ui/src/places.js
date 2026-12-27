// Where files live. An id is a number for the Telegram storage, and a text like
// "r3:/films/a.mkv" for a path on the storage 3. Everything that depends on the
// difference is in here, the rest of the interface only passes ids around.
import { api, post, request, ROOT } from './api.js'

export const KINDS = {
  telegram: { label: 'Telegram', icon: 'plane' },
  sftp: { label: 'SFTP', icon: 'server' },
  ftp: { label: 'FTP', icon: 'swap' },
  webdav: { label: 'WebDAV', icon: 'cloud' },
}

export const isRemote = (id) => typeof id === 'string'
export const makeId = (remote, path) => `r${remote}:${path}`
export const rootOf = (storage) => (storage ? makeId(storage, '/') : ROOT)
export const isRoot = (id) => id === ROOT || (isRemote(id) && split(id).path === '/')

export function split(id) {
  if (!isRemote(id)) return { remote: 0, path: '' }
  const at = id.indexOf(':')
  return { remote: Number(id.slice(1, at)), path: id.slice(at + 1) }
}

// storageOf is 0 for Telegram and otherwise the number of the storage.
export const storageOf = (id) => split(id).remote

const q = encodeURIComponent

export function contentUrl(node, inline = false) {
  const flag = inline ? 'inline=1' : ''
  if (!isRemote(node.id)) return `/api/nodes/${node.id}/content${flag && '?' + flag}`
  const { remote, path } = split(node.id)
  return `/api/remotes/${remote}/content?path=${q(path)}${flag && '&' + flag}`
}

function folderUrl(id) {
  if (!isRemote(id)) return `/nodes/${id}/folder`
  const { remote, path } = split(id)
  return `/remotes/${remote}/folder?path=${q(path)}`
}

// Folders that were open before show at once, while a fresh copy is on its way.
// An answer that is the same as the last one keeps the objects of that one, so
// nothing has to be drawn again.
const KEEP = 40
const cache = new Map() // id -> { text, data, seq }
const watchers = new Set()
let seq = 0

export const cachedFolder = (id) => cache.get(id)?.data

export function watchFolders(fn) {
  watchers.add(fn)
  return () => watchers.delete(fn)
}

function keep(id, text, run) {
  const old = cache.get(id)
  if (old && old.seq > run) return old.data
  const data = old?.text === text ? old.data : JSON.parse(text)
  cache.delete(id)
  cache.set(id, { text, data, seq: run })
  for (const key of cache.keys()) {
    if (cache.size <= KEEP) break
    cache.delete(key)
  }
  if (data !== old?.data) for (const fn of watchers) fn(id, data)
  return data
}

export async function fetchFolder(id) {
  const run = ++seq
  try {
    return keep(id, await request(folderUrl(id)), run)
  } catch (err) {
    if (err.status === 404) cache.delete(id)
    throw err
  }
}

const underway = new Set()
let hover = 0

// prefetch loads a folder that the pointer rests on, before it is clicked.
export function prefetch(id) {
  clearTimeout(hover)
  if (cache.has(id) || underway.has(id)) return
  hover = setTimeout(() => {
    underway.add(id)
    fetchFolder(id)
      .catch(() => {})
      .finally(() => underway.delete(id))
  }, 70)
}
export const cancelPrefetch = () => clearTimeout(hover)

// forgetStorage drops what is known about a storage, after it was changed or
// removed.
export function forgetStorage(remote) {
  for (const id of cache.keys()) if (storageOf(id) === remote) cache.delete(id)
}

export async function search(id, text, signal) {
  if (!isRemote(id)) return { items: await api('/search?q=' + q(text), { signal }), complete: true }
  const { remote, path } = split(id)
  return api(`/remotes/${remote}/search?path=${q(path)}&q=${q(text)}`, { signal })
}

export function makeFolder(parent, name) {
  if (!isRemote(parent)) return post(`/nodes/${parent}/mkdir`, { name })
  const { remote, path } = split(parent)
  return post(`/remotes/${remote}/mkdir`, { path, name })
}

export function renameEntry(id, name) {
  if (!isRemote(id)) return api(`/nodes/${id}`, { method: 'PATCH', body: { name } })
  const { remote, path } = split(id)
  return post(`/remotes/${remote}/rename`, { path, name })
}

// removeEntries moves files to the trash, or deletes them for good on storages
// that have none.
export function removeEntries(ids) {
  const remote = storageOf(ids[0])
  if (!remote) return post('/delete', { ids })
  return post(`/remotes/${remote}/delete`, { paths: ids.map((id) => split(id).path) })
}

// send moves within a storage right away. Everything else is a transfer that
// goes on in the background; then the answer is true.
export async function send(ids, target, move) {
  const remote = storageOf(target)
  if (move && ids.every((id) => storageOf(id) === remote)) {
    if (remote) await post(`/remotes/${remote}/move`, { paths: ids.map((id) => split(id).path), target: split(target).path })
    else await post('/move', { ids, target })
    return false
  }
  await post('/transfers', { sources: ids.map(String), target: String(target), move })
  return true
}

export function endShares(id) {
  if (!isRemote(id)) return api(`/nodes/${id}/shares`, { method: 'DELETE' })
  const { remote, path } = split(id)
  return api(`/remotes/${remote}/shares?path=${q(path)}`, { method: 'DELETE' })
}

export const folderSize = (id) => {
  const { remote, path } = split(id)
  return api(`/remotes/${remote}/size?path=${q(path)}`)
}

// downloadUrl is the address of a file, or of an archive with several entries.
export async function downloadUrl(nodes) {
  if (nodes.length === 1 && !nodes[0].isDir) return contentUrl(nodes[0])
  const { remote } = split(nodes[0].id)
  const paths = nodes.map((n) => split(n.id).path)
  const url = remote ? `/api/remotes/${remote}/zip?${paths.map((p) => 'path=' + q(p)).join('&')}` : `/api/zip?ids=${nodes.map((n) => n.id).join(',')}`
  // Servers and proxies cut long addresses off.
  if (url.length < 2000) return url
  const { ticket } = await post('/zip', remote ? { remote, paths } : { ids: nodes.map((n) => n.id) })
  return `/api/zip?ticket=${ticket}`
}
