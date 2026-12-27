// The connected storages besides Telegram, as the server last reported them.
import { api } from './api.js'
import { forgetStorage } from './places.js'
import { forget, loadOpen, refreshStorage } from './tree.svelte.js'

let list = $state.raw([])
let known = $state(false)

export const remotes = () => list
export const remotesKnown = () => known
export const remoteById = (id) => list.find((r) => r.id === id)

const THROTTLE = 1500
const waiting = new Set()

// refreshLater reads a storage again after its content changed. A running
// transfer changes it all the time, so this happens every now and then only.
function refreshLater(id) {
  if (waiting.has(id)) return
  waiting.add(id)
  setTimeout(async () => {
    waiting.delete(id)
    if (remoteById(id)) await refreshStorage(id)
  }, THROTTLE)
}

// setRemotes takes over a new list and returns the ids whose content changed.
export function setRemotes(next) {
  const changed = []
  for (const r of next) {
    const old = remoteById(r.id)
    if (old && old.v !== r.v) {
      changed.push(r.id)
      refreshLater(r.id)
    }
  }
  for (const r of list) {
    if (next.some((n) => n.id === r.id)) continue
    forgetStorage(r.id)
    forget(r.id)
  }
  list = next
  if (!known) loadOpen(next)
  known = true
  return changed
}

export async function loadRemotes() {
  return setRemotes(await api('/remotes'))
}
