export const ROOT = 1

export class ApiError extends Error {
  constructor(message, status) {
    super(message)
    this.status = status
  }
}

// request returns the answer as text, for callers that compare it with the last
// one before they parse it.
export async function request(path, { method = 'GET', body, headers, raw, signal } = {}) {
  const res = await fetch('/api' + path, {
    method,
    headers: {
      'X-Telex': '1',
      ...(body !== undefined && !raw ? { 'Content-Type': 'application/json' } : {}),
      ...headers,
    },
    body: raw ? body : body !== undefined ? JSON.stringify(body) : undefined,
    signal,
  })
  const text = await res.text()
  if (!res.ok) {
    const err = new ApiError(parse(text)?.error ?? `Fehler ${res.status}`, res.status)
    err.headers = res.headers
    throw err
  }
  return text
}

function parse(text) {
  try {
    return text ? JSON.parse(text) : null
  } catch {
    return null
  }
}

export const api = async (path, options) => parse(await request(path, options))

export const post = (path, body = {}) => api(path, { method: 'POST', body })

// Uploads a small file, for example a picture dropped into a note. A name that
// is taken gets a number. Returns the stored file.
export async function uploadSmall(parentId, file, name = file.name) {
  const dot = name.lastIndexOf('.')
  const [stem, ext] = dot > 0 ? [name.slice(0, dot), name.slice(dot)] : [name, '']
  let up
  for (let i = 1; !up; i++) {
    try {
      up = await post('/uploads', { parentId, name: i === 1 ? name : `${stem} (${i})${ext}`, size: file.size, mtime: Math.floor(Date.now() / 1000) })
    } catch (err) {
      if (err.status !== 409 || i > 50) throw err
    }
  }
  const chunk = 8 << 20
  for (let offset = 0; ; offset += chunk) {
    const res = await api(`/uploads/${up.id}`, { method: 'PATCH', raw: true, body: file.slice(offset, offset + chunk), headers: { 'X-Upload-Offset': String(offset) } })
    if (res.node) return res.node
    if (offset + chunk >= file.size) throw new Error('Upload unvollständig')
  }
}

// The clipboard API only exists on HTTPS and localhost, plain HTTP needs the old way.
export async function copyText(text) {
  if (navigator.clipboard) return navigator.clipboard.writeText(text)
  const area = document.createElement('textarea')
  area.value = text
  // While a dialog is open everything outside of it is inert and cannot be selected.
  const dialogs = document.querySelectorAll('dialog[open]')
  ;(dialogs[dialogs.length - 1] ?? document.body).append(area)
  area.select()
  const ok = document.execCommand('copy')
  area.remove()
  if (!ok) throw new Error('Kopieren nicht möglich')
}

const sizeFormat = new Intl.NumberFormat('de-DE', { maximumFractionDigits: 1 })
const dateFormat = new Intl.DateTimeFormat('de-DE', { dateStyle: 'short', timeStyle: 'short' })

export function formatSize(n) {
  if (n === undefined || n === null) return ''
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let v = n
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${i === 0 ? v : sizeFormat.format(v)} ${units[i]}`
}

export function formatDate(unix) {
  if (!unix) return ''
  return dateFormat.format(unix * 1000)
}

const KINDS = [
  ['image', /\.(png|jpe?g|gif|webp|bmp|svg|heic|avif)$/i],
  ['video', /\.(mp4|mkv|avi|mov|webm|m4v|wmv)$/i],
  ['audio', /\.(mp3|flac|wav|ogg|m4a|aac|opus)$/i],
  ['archive', /\.(zip|rar|7z|tar|gz|bz2|xz|iso)$/i],
  ['pdf', /\.pdf$/i],
  ['doc', /\.(docx?|odt|rtf|txt|md|xlsx?|ods|csv|pptx?|odp)$/i],
  ['code', /\.(js|ts|go|py|c|cpp|h|cs|java|rs|html?|css|json|ya?ml|sh|ps1|xml|sql)$/i],
]

export function kindOf(node) {
  if (node.isDir) return node.kind ?? 'folder'
  return KINDS.find(([, re]) => re.test(node.name))?.[0] ?? 'file'
}

export function stateLabel(node) {
  if (node.isDir) return ''
  if (node.state === 'pending') return 'Wird übertragen'
  if (node.state === 'failed') return 'Fehlgeschlagen'
  if (node.verifyStatus === 'ok') return `Geprüft am ${formatDate(node.verifiedAt)}`
  if (node.verifyStatus === 'present') return `Vorhanden am ${formatDate(node.verifiedAt)}`
  if (node.verifyStatus === 'bad') return 'Fehlt oder beschädigt'
  if (node.verifyStatus === 'error') return 'Prüfung nicht möglich'
  return 'Nicht geprüft'
}

export function typeLabel(node) {
  if (node.isDir) return 'Dateiordner'
  const labels = { image: 'Bild', video: 'Video', audio: 'Audio', archive: 'Archiv', pdf: 'PDF-Dokument', doc: 'Dokument', code: 'Quelltext' }
  const label = labels[kindOf(node)]
  if (label) return label
  const ext = node.name.includes('.') ? node.name.split('.').pop().toUpperCase() : ''
  return ext ? `${ext}-Datei` : 'Datei'
}

// Files the text editor opens: plain text, notes, data and code.
const EDITABLE = /\.(txt|text|md|markdown|mdx|rst|adoc|org|tex|bib|csv|tsv|log|json|jsonc|json5|jsonl|ya?ml|toml|ini|cfg|conf|env|properties|xml|xsd|xsl|html?|css|scss|sass|less|js|mjs|cjs|jsx|ts|tsx|vue|svelte|astro|go|mod|py|sh|bash|zsh|fish|ps1|psm1|bat|cmd|sql|c|cc|cpp|cxx|h|hpp|cs|java|kt|kts|gradle|groovy|swift|dart|rs|php|rb|pl|lua|r|jl|ex|exs|hs|scala|clj|proto|graphql|tf|nginx|service|diff|patch|srt|vtt|ics|vcf|canvas|base|gitignore|gitattributes|gitmodules|dockerignore|editorconfig|npmrc)$/i
export const EDIT_LIMIT = 5 << 20

export function editable(node) {
  return !node.isDir && (EDITABLE.test(node.name) || /^\.env(\.|$)|^(dockerfile|makefile|cmakelists\.txt|caddyfile|readme|license|changelog)$/i.test(node.name))
}

// Names sort as people expect: umlauts next to their vowel, "Teil 2" before "Teil 10".
const collator = new Intl.Collator('de', { numeric: true, sensitivity: 'base' })
export const compareNames = (a, b) => collator.compare(a, b)
