// The columns of the details view. The ones marked telegram exist only there.
import { formatDate, formatSize, stateLabel, typeLabel } from './api.js'

const changed = (n) => n.trashedAt || n.mtime

export const COLUMNS = [
  { key: 'mtime', label: 'Änderungsdatum', width: 150, value: changed, text: (n) => formatDate(changed(n)) },
  { key: 'ctime', label: 'Erstellt', width: 150, telegram: true, value: (n) => n.ctime, text: (n) => formatDate(n.ctime) },
  { key: 'type', label: 'Typ', width: 125, value: typeLabel, text: typeLabel },
  { key: 'size', label: 'Größe', width: 95, right: true, value: (n) => n.size, text: (n) => (n.isDir && n.remote ? '' : formatSize(n.size)) },
  { key: 'enc', label: 'Verschlüsselung', width: 130, telegram: true, value: (n) => (n.isDir ? '' : n.encrypted ? 'a' : 'b'), text: (n) => (n.isDir ? '' : n.encrypted ? 'Verschlüsselt' : 'Unverschlüsselt') },
  { key: 'share', label: 'Freigabe', width: 90, value: (n) => (n.shared ? 0 : 1), text: (n) => (n.shared ? 'Geteilt' : '') },
  { key: 'state', label: 'Zustand', width: 180, telegram: true, value: stateLabel, text: stateLabel },
  { key: 'files', label: 'Dateien', width: 80, right: true, telegram: true, value: (n) => n.fileCount ?? 0, text: (n) => (n.isDir ? String(n.fileCount ?? 0) : '') },
  { key: 'segments', label: 'Segmente', width: 90, right: true, telegram: true, value: (n) => n.segments, text: (n) => String(n.segments) },
  { key: 'md5', label: 'MD5', width: 290, mono: true, telegram: true, value: (n) => n.md5 ?? '', text: (n) => n.md5 ?? '' },
  { key: 'sha256', label: 'SHA-256', width: 470, mono: true, telegram: true, value: (n) => n.sha256 ?? '', text: (n) => n.sha256 ?? '' },
]
export const DEFAULT_COLUMNS = ['mtime', 'type', 'size', 'enc', 'state']

const KEY = 'telex-columns'

function read() {
  try {
    const saved = JSON.parse(localStorage.getItem(KEY))
    if (Array.isArray(saved?.visible)) return { visible: saved.visible, widths: saved.widths ?? {} }
  } catch {}
  return { visible: DEFAULT_COLUMNS, widths: {} }
}

export const prefs = $state(read())

export function savePrefs() {
  try {
    localStorage.setItem(KEY, JSON.stringify(prefs))
  } catch {}
}

export function toggleColumn(key) {
  const on = prefs.visible.includes(key)
  prefs.visible = COLUMNS.map((c) => c.key).filter((k) => (k === key ? !on : prefs.visible.includes(k)))
  savePrefs()
}

export const widthOf = (col) => prefs.widths[col.key] ?? col.width

// fitting returns the columns to show in a width. As long as nobody chose
// columns, the less important ones give way before the list has to scroll.
const GIVE_WAY = ['enc', 'type', 'state', 'mtime']
export function fitting(width, name, telegram) {
  let columns = COLUMNS.filter((c) => prefs.visible.includes(c.key) && (telegram || !c.telegram))
  if (prefs.visible.join() !== DEFAULT_COLUMNS.join()) return columns
  const total = () => columns.reduce((sum, c) => sum + widthOf(c), name)
  for (const key of GIVE_WAY) {
    if (total() <= width) break
    columns = columns.filter((c) => c.key !== key)
  }
  return columns
}

export const labelOf = (col, trash) => (trash && col.key === 'mtime' ? 'Gelöscht am' : col.label)
