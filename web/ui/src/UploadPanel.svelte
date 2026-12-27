<script>
  import { api, formatSize, post } from './api.js'
  import { formatDuration, track } from './eta.js'
  import { isRemote, storageOf } from './places.js'
  import { cancel, cancelTransfer, clearFinished, retry, retryTransfer, transfers, uploads } from './uploads.svelte.js'
  import Icon from './Icon.svelte'

  let { verify, storages, onverifychange, onerror } = $props()
  let collapsed = $state(false)
  let tick = $state(0)

  $effect(() => {
    const timer = setInterval(() => tick++, 1000)
    return () => clearInterval(timer)
  })

  // More rows than anybody reads only make the page slow.
  const LIMIT = 60
  const RANK = { error: 0, running: 1, server: 2, queued: 3, skipped: 4, finished: 5 }
  const nameOf = (id) => (id ? (storages.find((s) => s.id === storageOf(isNaN(id) ? id : Number(id)))?.name ?? 'Speicher') : '')
  const steps = (item) => ['Server', nameOf(item.parentId), 'Fertig']
  const AUTO_CLOSE = 10000
  const ACTIVE = ['queued', 'running', 'server']

  const visible = $derived(uploads.items.filter((i) => i.state !== 'canceled'))
  const listed = $derived(visible.length > LIMIT ? visible.toSorted((a, b) => RANK[a.state] - RANK[b.state]).slice(0, LIMIT) : visible)
  // Uploads to other storages end with a transfer, which their own row shows.
  const moving = $derived.by(() => {
    const own = new Set(uploads.items.filter((i) => i.state === 'server').map((i) => i.transferId))
    return transfers().filter((t) => !own.has(t.id))
  })
  const active = $derived(visible.filter((i) => ACTIVE.includes(i.state)).length + moving.filter((t) => t.state === 'pending').length + (verify?.running ? 1 : 0))
  const showVerify = $derived(verify && verify.total > 0)
  const total = $derived(visible.length + moving.length + (showVerify ? 1 : 0))
  const pct = (a, b) => (b > 0 ? Math.round((a / b) * 100) : 100)

  const stepOf = (item) => (item.state === 'finished' ? 2 : item.state === 'server' ? 1 : 0)
  const hashing = (item) => item.state === 'running' && item.sent >= item.size
  const failed = (item) => item.state === 'error' || item.job?.state === 'failed' || item.transfer?.state === 'failed'

  function line(key, done, size, label) {
    tick
    const { speed, seconds } = track(key, done, size)
    const parts = [`${label}: ${formatSize(done)} von ${formatSize(size)}`]
    if (speed > 0) parts.push(`${formatSize(speed)}/s`)
    parts.push(formatDuration(seconds))
    return parts.join(' · ')
  }

  function detail(item) {
    if (item.state === 'queued') return 'Wartet auf den Start'
    if (item.state === 'skipped') return 'Übersprungen, Datei existiert bereits'
    if (item.state === 'error') return item.error
    if (item.state === 'finished') return item.from ? `${item.moved ? 'Verschoben' : 'Kopiert'} nach „${nameOf(item.parentId)}“` : isRemote(item.parentId) ? `Auf „${nameOf(item.parentId)}“ gespeichert` : 'Bei Telegram gespeichert, Größe bestätigt'
    if (item.state === 'running') {
      if (item.error) return item.error
      if (hashing(item)) return 'Komplett auf dem Server, wird abgeschlossen'
      return line(item.key, item.sent, item.size, 'Zum Server')
    }
    if (item.transfer) return moveDetail(item.transfer)
    const job = item.job
    if (job?.state === 'failed') return job.error || 'Übertragung zu Telegram fehlgeschlagen'
    if (job?.error) return `Neuer Versuch folgt: ${job.error}`
    if (!job?.sent) return 'Liegt auf dem Server, wartet auf Telegram'
    return line(`job-${item.nodeId}`, job.sent, job.total, 'Zu Telegram')
  }

  function moveDetail(t) {
    if (t.state === 'failed') return t.error || 'Übertragung fehlgeschlagen'
    if (t.error && !t.active) return `Neuer Versuch folgt: ${t.error}`
    if (!t.active) return 'Wartet auf den Start'
    if (!t.sent) return t.isDir ? 'Ordner wird gelesen' : 'Verbindung wird aufgebaut'
    return line(`transfer-${t.id}`, t.sent, t.total, `Nach „${nameOf(t.dst)}“`)
  }

  const call = (promise) => promise.catch((err) => onerror(err.message))

  const barValue = (item) => item.transfer ? pct(item.transfer.sent, item.transfer.total) : (item.state === 'server' ? pct(item.job?.sent ?? 0, item.size) : pct(item.sent, item.size))

  // The overall estimate covers both legs: into the server and on to Telegram.
  const remaining = $derived.by(() => {
    tick
    let bytes = 0
    let speed = 0
    for (const i of uploads.items) {
      if (i.state === 'running' || i.state === 'queued') bytes += i.size - i.sent + i.size
      if (i.state === 'running') speed ||= track(i.key, i.sent, i.size).speed
      if (i.state === 'server' && i.job) {
        bytes += i.job.total - i.job.sent
        if (i.job.sent > 0) speed = track(`job-${i.nodeId}`, i.job.sent, i.job.total).speed || speed
      }
    }
    for (const t of transfers()) {
      if (t.state !== 'pending') continue
      bytes += t.total - t.sent
      if (t.sent > 0) speed = track(`transfer-${t.id}`, t.sent, t.total).speed || speed
    }
    return bytes > 0 && speed > 0 ? formatDuration(bytes / speed) : ''
  })

  async function stopVerify() {
    try {
      await api('/verify', { method: 'DELETE' })
      onverifychange()
    } catch (err) {
      onerror(err.message)
    }
  }

  function clearDone() {
    clearFinished()
    if (showVerify && !verify.running) stopVerify()
  }

  // Once nothing runs and nothing went wrong, the panel clears itself after a
  // while, unless the pointer rests on it.
  let hovered = $state(false)
  const failures = $derived(visible.some(failed) || moving.some((t) => t.state === 'failed') || (showVerify && !verify.running && (verify.bad?.length || verify.failed?.length)))
  $effect(() => {
    visible.length
    if (total === 0 || active > 0 || failures || hovered) return
    const timer = setTimeout(clearDone, AUTO_CLOSE)
    return () => clearTimeout(timer)
  })
</script>

{#if total > 0}
  <section class="panel" aria-label="Übertragungen" onmouseenter={() => (hovered = true)} onmouseleave={() => (hovered = false)}>
    <header>
      <button class="title" onclick={() => (collapsed = !collapsed)} aria-expanded={!collapsed}>
        <Icon name={collapsed ? 'up' : 'down'} size={15} />
        <span>{active ? `Übertragungen (${active} aktiv)` : 'Übertragungen abgeschlossen'}{remaining ? `, ${remaining}` : ''}</span>
      </button>
      <button class="icon" title="Abgeschlossene entfernen" aria-label="Abgeschlossene entfernen" onclick={clearDone}><Icon name="check" size={17} /></button>
    </header>
    {#if !collapsed}
      <ul>
        {#if showVerify}
          <li>
            <div class="line">
              <span class="name">{verify.running ? `Prüfung: ${verify.current}` : 'Prüfung abgeschlossen'}</span>
              {#if verify.running}
                <button class="icon sm" title="Prüfung abbrechen" aria-label="Prüfung abbrechen" onclick={stopVerify}><Icon name="close" size={14} /></button>
              {:else}
                <button class="icon sm" title="Bestätigen" aria-label="Bestätigen" onclick={stopVerify}><Icon name="check" size={14} /></button>
              {/if}
            </div>
            <progress max="100" value={verify.bytesTotal > 0 ? pct(verify.bytesDone, verify.bytesTotal) : pct(verify.done, verify.total)}></progress>
            {#if verify.running}
              <small>{verify.done} von {verify.total} Dateien{verify.bytesTotal > 0 ? ` · ${line('verify', verify.bytesDone, verify.bytesTotal, 'Geladen')}` : ''}</small>
            {:else}
              <small class:bad={verify.bad?.length}>
                {verify.done} geprüft, {verify.bad?.length ?? 0} fehlen oder beschädigt, {verify.failed?.length ?? 0} nicht prüfbar
              </small>
            {/if}
          </li>
        {/if}
        {#each moving as t (t.id)}
          <li>
            <div class="line">
              <span class="name" title={t.name}>{t.name}</span>
              {#if t.error}
                <button class="icon sm" title="Jetzt wiederholen" aria-label="Jetzt wiederholen" onclick={() => call(retryTransfer(t.id))}><Icon name="restore" size={15} /></button>
              {/if}
              <button class="icon sm" title="Abbrechen" aria-label="Abbrechen" onclick={() => call(cancelTransfer(t.id))}><Icon name="close" size={14} /></button>
            </div>
            <span class="way">{t.upload ? 'Hochgeladen' : nameOf(t.src)}<Icon name="forward" size={12} />{nameOf(t.dst)}{t.move ? ' · wird verschoben' : ''}</span>
            {#if t.active}<progress max={t.sent ? 100 : undefined} value={t.sent ? pct(t.sent, t.total) : undefined}></progress>{/if}
            <small class:bad={t.state === 'failed'}>{moveDetail(t)}</small>
          </li>
        {/each}
        {#each listed as item (item.key)}
          <li>
            <div class="line">
              <span class="name" title={item.name}>{item.name}</span>
              {#if item.state === 'error'}
                <button class="icon sm" title="Wiederholen" aria-label="Wiederholen" onclick={() => retry(item)}><Icon name="restore" size={15} /></button>
              {/if}
              {#if item.state === 'server' && (item.job?.error || item.job?.state === 'failed')}
                <button class="icon sm" title="Jetzt wiederholen" aria-label="Jetzt wiederholen" onclick={() => post(`/nodes/${item.nodeId}/retry`).catch((err) => onerror(err.message))}><Icon name="restore" size={15} /></button>
              {/if}
              {#if item.transfer}
                {#if item.transfer.error}<button class="icon sm" title="Jetzt wiederholen" aria-label="Jetzt wiederholen" onclick={() => call(retryTransfer(item.transferId))}><Icon name="restore" size={15} /></button>{/if}
                <button class="icon sm" title="Abbrechen" aria-label="Abbrechen" onclick={() => call(cancelTransfer(item.transferId))}><Icon name="close" size={14} /></button>
              {/if}
              {#if item.state === 'queued' || item.state === 'running' || item.state === 'error'}
                <button class="icon sm" title="Abbrechen" aria-label="Abbrechen" onclick={() => cancel(item)}><Icon name="close" size={14} /></button>
              {/if}
            </div>
            {#if item.state !== 'skipped' && !item.from}
              <ol class="steps" class:failed={failed(item)}>
                {#each steps(item) as step, i (i)}
                  <li class:done={i < stepOf(item) || item.state === 'finished'} class:current={i === stepOf(item) && item.state !== 'finished'}>
                    {#if i < stepOf(item) || item.state === 'finished'}<Icon name="check" size={11} />{/if}{step}
                  </li>
                {/each}
              </ol>
            {/if}
            {#if hashing(item)}
              <progress></progress>
            {:else if item.state === 'running' || (item.state === 'server' && (item.job?.sent > 0 || item.transfer?.sent > 0))}
              <progress max="100" value={barValue(item)}></progress>
            {/if}
            <small class:bad={failed(item)}>{detail(item)}</small>
          </li>
        {/each}
        {#if visible.length > listed.length}<li><small>und {(visible.length - listed.length).toLocaleString('de-DE')} weitere</small></li>{/if}
      </ul>
    {/if}
  </section>
{/if}

<style>
  .panel {
    position: fixed;
    right: 16px;
    bottom: 48px;
    width: min(380px, calc(100vw - 32px));
    z-index: 30;
    background: var(--surface);
    border: 1px solid var(--line-strong);
    border-radius: var(--radius-l);
    box-shadow: var(--shadow-lg);
    overflow: hidden;
  }
  header {
    display: flex;
    align-items: center;
    padding: 3px 6px 3px 4px;
    border-bottom: 1px solid var(--line);
    background: var(--surface-2);
  }
  .title {
    flex: 1;
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 0 12px;
    border: 0;
    background: none;
    text-align: left;
    font-weight: 600;
    min-height: 40px;
    cursor: pointer;
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
    max-height: 340px;
    overflow: auto;
  }
  ul > li {
    padding: 10px 16px;
    border-bottom: 1px solid var(--line);
  }
  ul > li:last-child {
    border-bottom: 0;
  }
  .steps {
    display: flex;
    gap: 4px;
    list-style: none;
    margin: 2px 0 4px;
    padding: 0;
    font-size: 12px;
    color: var(--muted);
  }
  .steps li {
    display: inline-flex;
    align-items: center;
    gap: 3px;
    padding: 1px 8px;
    border: 1px solid var(--line-strong);
    border-radius: 999px;
  }
  .steps li.done {
    color: var(--accent);
    border-color: transparent;
    background: var(--accent-soft);
  }
  .steps li.current {
    color: var(--text);
    border-color: var(--text);
    font-weight: 600;
  }
  .steps.failed li.current {
    color: var(--danger);
    border-color: var(--danger);
  }
  .line {
    display: flex;
    align-items: center;
    gap: 2px;
    min-height: 24px;
  }
  .way {
    display: flex;
    align-items: center;
    gap: 6px;
    color: var(--muted);
    font-size: 12.5px;
  }
  .name {
    flex: 1;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .sm {
    width: 28px;
    height: 28px;
  }
  progress {
    display: block;
    width: 100%;
    margin: 6px 0 4px;
  }
  small {
    color: var(--muted);
    overflow-wrap: anywhere;
  }
  small.bad {
    color: var(--danger);
  }
  @media (pointer: coarse) {
    .sm {
      width: 40px;
      height: 40px;
    }
    .line {
      min-height: 40px;
    }
  }
</style>
