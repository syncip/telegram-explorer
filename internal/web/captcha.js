// The visitor's side of the check for shares, see captcha.go. The same file runs
// as a worker for the proof of work.
'use strict'

// SHA-256 of a short ASCII text. crypto.subtle is missing on pages without
// HTTPS, and it would be slower for many tiny inputs.
const K = new Int32Array(64)
const START = new Int32Array(8)
{
  let n = 0
  for (let c = 2; n < 64; c++) {
    let prime = true
    for (let d = 2; d * d <= c; d++) if (c % d === 0) { prime = false; break }
    if (!prime) continue
    const frac = (v) => ((v - Math.floor(v)) * 4294967296) | 0
    if (n < 8) START[n] = frac(Math.sqrt(c))
    K[n++] = frac(Math.cbrt(c))
  }
}
const W = new Int32Array(64)
function zeros(text) {
  // One block holds up to 55 characters, which is more than ever comes here.
  const w = W, k = K, s = START, len = text.length
  for (let i = 0; i < 16; i++) w[i] = 0
  for (let i = 0; i < len; i++) w[i >> 2] |= text.charCodeAt(i) << (24 - (i & 3) * 8)
  w[len >> 2] |= 0x80 << (24 - (len & 3) * 8)
  w[15] = len * 8
  // Everything stays a 32 bit integer, which is what makes this fast.
  for (let i = 16; i < 64; i++) {
    const a = w[i - 15], b = w[i - 2]
    const x = (a >>> 7 | a << 25) ^ (a >>> 18 | a << 14) ^ (a >>> 3)
    const y = (b >>> 17 | b << 15) ^ (b >>> 19 | b << 13) ^ (b >>> 10)
    w[i] = (((w[i - 16] + w[i - 7]) | 0) + ((x + y) | 0)) | 0
  }
  let a = s[0], b = s[1], c = s[2], d = s[3], e = s[4], f = s[5], g = s[6], h = s[7]
  for (let i = 0; i < 64; i++) {
    const x = (e >>> 6 | e << 26) ^ (e >>> 11 | e << 21) ^ (e >>> 25 | e << 7)
    const y = (a >>> 2 | a << 30) ^ (a >>> 13 | a << 19) ^ (a >>> 22 | a << 10)
    const t = (((((h + x) | 0) + ((e & f) ^ (~e & g))) | 0) + ((k[i] + w[i]) | 0)) | 0
    const u = (y + ((a & b) ^ (a & c) ^ (b & c))) | 0
    h = g; g = f; f = e; e = (d + t) | 0; d = c; c = b; b = a; a = (t + u) | 0
  }
  const first = (a + s[0]) | 0
  return first ? Math.clz32(first) : 32 + Math.clz32((b + s[1]) | 0)
}
function work({ salt, bits }) {
  for (let n = 0; ; n++) if (zeros(salt + ':' + n) >= bits) return String(n)
}

if (typeof document === 'undefined') {
  onmessage = (e) => postMessage(work(e.data))
} else {
  const opened = performance.now()
  const root = document.querySelector('[data-check]')
  const box = root.querySelector('button')
  const label = root.querySelector('[data-label]')
  const puzzle = root.querySelector('form')
  const picture = puzzle.querySelector('img')
  const field = puzzle.querySelector('input')
  const note = root.querySelector('[role=status]')
  const base = location.pathname.replace(/\/+$/, '') + '/check'

  const trace = []
  let down = null
  let up = 0
  let keyDown = 0
  let keyHeld = 0
  let keys = 0
  addEventListener('pointermove', (e) => {
    if (!e.isTrusted) return
    const last = trace[trace.length - 1]
    if (last && last[1] === e.clientX && last[2] === e.clientY) return
    trace.push([Math.round(e.timeStamp * 10) / 10, e.clientX, e.clientY])
    if (trace.length > 120) trace.shift()
  }, { passive: true, capture: true })
  addEventListener('pointerdown', (e) => { down = e }, true)
  addEventListener('pointerup', (e) => { up = e.timeStamp }, true)
  addEventListener('keydown', (e) => { if (!e.repeat) { keys++; keyDown = e.timeStamp } }, true)
  addEventListener('keyup', (e) => { keyHeld = e.timeStamp - keyDown }, true)

  const environment = () => {
    const out = []
    const n = navigator
    const chrome = /Chrome\//.test(n.userAgent)
    const phone = /Android|iPhone|iPad|Mobile/.test(n.userAgent)
    if (n.webdriver) out.push('webdriver')
    if (/Headless/i.test(n.userAgent)) out.push('headless')
    const traces = /^(cdc_|\$cdc_|__playwright|__pw_|__puppeteer|_selenium|__selenium|__webdriver|__nightmare|callPhantom|_phantom)/
    if (Object.getOwnPropertyNames(window).concat(Object.getOwnPropertyNames(document)).some((k) => traces.test(k))) out.push('automation')
    if (!outerWidth || !outerHeight) out.push('nowindow')
    if (document.visibilityState !== 'visible') out.push('hidden')
    if (!document.hasFocus()) out.push('nofocus')
    if (!n.languages || !n.languages.length) out.push('nolanguage')
    if (chrome && !phone && n.plugins && !n.plugins.length) out.push('noplugins')
    // An attached debugger looks into objects that are logged.
    let seen = false
    const bait = new Error('')
    Object.defineProperty(bait, 'stack', { configurable: true, get: () => { seen = true; return '' } })
    console.debug(bait)
    if (seen) out.push('debugger')
    try {
      const gl = document.createElement('canvas').getContext('webgl')
      const info = gl && gl.getExtension('WEBGL_debug_renderer_info')
      if (info && /swiftshader|llvmpipe|software/i.test(gl.getParameter(info.UNMASKED_RENDERER_WEBGL))) out.push('software')
    } catch {}
    return out
  }

  const signals = (e) => {
    const r = box.querySelector('[data-box]').getBoundingClientRect()
    const env = environment()
    const s = { loaded: Math.round(e.timeStamp - opened), trusted: e.isTrusted, kind: 'none', trace: [], held: 0, offX: 99, offY: 99, jump: 0, contact: 0, keys, same: false, env }
    // Without a pointer, detail is 0: a key or a screen reader pressed it.
    if (e.detail === 0) {
      if (keyDown && e.timeStamp - keyDown < 3000) { s.kind = 'key'; s.held = Math.max(keyHeld, e.timeStamp - keyDown) }
      return s
    }
    if (!down) return s
    s.kind = down.pointerType || 'mouse'
    s.held = (up || e.timeStamp) - down.timeStamp
    s.offX = down.clientX - (r.left + r.width / 2)
    s.offY = down.clientY - (r.top + r.height / 2)
    s.contact = Math.max(down.width || 0, down.height || 0)
    if (s.kind === 'touch') {
      if (!navigator.maxTouchPoints) env.push('notouch')
      return s
    }
    s.trace = trace.filter((p) => p[0] <= down.timeStamp + 1)
    const last = s.trace[s.trace.length - 1]
    if (last) s.jump = Math.hypot(last[1] - down.clientX, last[2] - down.clientY)
    s.same = down.screenX === down.clientX && down.screenY === down.clientY && outerHeight - innerHeight > 40
    return s
  }

  const post = async (step, body) => {
    const res = await fetch(base + step, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw Object.assign(new Error(data.error || 'Das hat nicht geklappt, bitte noch einmal.'), { status: res.status })
    return data
  }

  const solve = (task) => new Promise((resolve) => {
    let worker
    try { worker = new Worker('/captcha.js') } catch { return resolve(work(task)) }
    worker.onmessage = (e) => { worker.terminate(); resolve(e.data) }
    worker.onerror = () => { worker.terminate(); resolve(work(task)) }
    worker.postMessage(task)
  })

  // The work starts with the page, so nobody has to wait for it later.
  let ready
  const prepare = () => {
    ready = post('', {}).then(async (task) => ({ id: task.id, nonce: await solve(task) }))
    ready.catch(() => {})
  }
  prepare()

  const show = (state, text = '') => { root.dataset.state = state; note.textContent = text }
  let id

  const next = (r) => {
    if (r.ok) {
      show('done')
      label.textContent = 'Geprüft'
      location.reload()
      return
    }
    id = r.id
    picture.src = r.picture
    field.value = ''
    field.maxLength = r.digits
    puzzle.hidden = false
    show('ask')
    field.focus()
  }
  const failed = (e) => {
    puzzle.hidden = true
    show('', e.message)
    prepare()
  }

  box.addEventListener('click', async (e) => {
    if (root.dataset.state) return
    const s = signals(e)
    show('busy')
    try {
      const { id, nonce } = await ready
      next(await post('/solve', { id, nonce, signals: s }))
    } catch (err) { failed(err) }
  })

  const answer = async (text) => {
    try {
      const r = await post('/answer', { id, answer: text })
      next(r)
      if (!r.ok && text) note.textContent = 'Das stimmte nicht. Hier ist ein neues Bild.'
    } catch (err) { failed(err) }
  }
  puzzle.addEventListener('submit', (e) => { e.preventDefault(); if (field.value.trim()) answer(field.value.trim()) })
  puzzle.querySelector('[data-other]').addEventListener('click', () => answer(''))
}
