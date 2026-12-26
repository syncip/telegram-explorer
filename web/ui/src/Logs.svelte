<script>
  import { api, formatDate } from './api.js'
  import Dialog from './Dialog.svelte'
  import Icon from './Icon.svelte'

  let { version, onerror } = $props()

  const LEVELS = { '': 'Alle Stufen', info: 'Info', warn: 'Warnungen', error: 'Fehler' }
  const LEVEL = { info: 'Info', warn: 'Warnung', error: 'Fehler' }
  const KINDS = { '': 'Alle Bereiche', upload: 'Upload', download: 'Download', share: 'Freigabe', delete: 'Löschen', verify: 'Prüfung', login: 'Anmeldung', telegram: 'Telegram', system: 'System' }

  let events = $state(null)
  let level = $state('')
  let kind = $state('')

  let asking = $state(false)
  let busy = $state(false)

  // Only the newest load counts, or a slow answer could undo a changed filter.
  let loads = 0
  async function load() {
    const run = ++loads
    try {
      const list = await api(`/logs?level=${level}&kind=${kind}`)
      if (run === loads) events = list
    } catch (err) {
      onerror(err.message)
    }
  }

  async function clear() {
    busy = true
    try {
      await api('/logs', { method: 'DELETE' })
      load()
    } catch (err) {
      onerror(err.message)
    }
    busy = asking = false
  }

  $effect(() => {
    level, kind, version
    load()
    const timer = setInterval(load, 4000)
    return () => clearInterval(timer)
  })
</script>

<div class="head">
  <select bind:value={level} aria-label="Stufe">
    {#each Object.entries(LEVELS) as [value, label] (value)}<option {value}>{label}</option>{/each}
  </select>
  <select bind:value={kind} aria-label="Bereich">
    {#each Object.entries(KINDS) as [value, label] (value)}<option {value}>{label}</option>{/each}
  </select>
  <span class="grow"></span>
  <button class="secondary" disabled={!events?.length} onclick={() => (asking = true)}><Icon name="trash" size={16} />Protokoll leeren</button>
</div>

{#if asking}
  <Dialog title="Protokoll leeren" onclose={() => (asking = false)}>
    <p>Alle Einträge werden gelöscht, auch die gerade ausgeblendeten. Das lässt sich nicht rückgängig machen.</p>
    <div class="actions">
      <button class="destructive" disabled={busy} onclick={clear}>Leeren</button>
      <button class="secondary" onclick={() => (asking = false)}>Abbrechen</button>
    </div>
  </Dialog>
{/if}

{#if events && events.length === 0}
  <div class="empty">Keine Einträge.</div>
{:else if events}
  <div class="wrap">
    <table>
      <thead><tr><th class="t">Zeit</th><th class="l">Stufe</th><th class="k">Bereich</th><th>Meldung</th></tr></thead>
      <tbody>
        {#each events as e (e.id)}
          <tr class={e.level}>
            <td>{formatDate(e.ts)}</td>
            <td><span class="lvl">{LEVEL[e.level] ?? e.level}</span></td>
            <td>{KINDS[e.kind] ?? e.kind}</td>
            <td class="m">{e.message}</td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
{/if}

<style>
  .head {
    position: sticky;
    top: 0;
    left: 0;
    z-index: 1;
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    padding: 12px 14px;
    background: var(--surface);
    border-bottom: 1px solid var(--line);
  }
  .grow {
    flex: 1;
  }
  .empty {
    display: grid;
    place-items: center;
    min-height: 240px;
    color: var(--muted);
  }
  .wrap {
    overflow-x: auto;
  }
  table {
    width: 100%;
    border-collapse: separate;
    border-spacing: 0;
  }
  th {
    height: 38px;
    padding: 0 12px;
    background: var(--surface-2);
    border-bottom: 1px solid var(--line-strong);
    text-align: left;
    font-size: 13px;
    font-weight: 600;
    color: var(--muted);
  }
  th:first-child,
  td:first-child {
    padding-left: 18px;
  }
  tbody tr:hover {
    background: var(--hover);
  }
  .t {
    width: 150px;
  }
  .l {
    width: 110px;
  }
  .k {
    width: 110px;
  }
  td {
    padding: 9px 12px;
    border-bottom: 1px solid var(--line);
    vertical-align: top;
    white-space: nowrap;
  }
  td:first-child {
    color: var(--muted);
    font-variant-numeric: tabular-nums;
  }
  td.m {
    white-space: normal;
    overflow-wrap: anywhere;
    min-width: 220px;
  }
  .lvl {
    display: inline-block;
    padding: 1px 10px;
    border-radius: 99px;
    background: var(--accent-soft);
    color: var(--accent);
    font-size: 12.5px;
    font-weight: 600;
  }
  tr.warn .lvl {
    background: color-mix(in srgb, var(--warning) 20%, transparent);
    color: var(--warning-text);
  }
  tr.error .lvl {
    background: color-mix(in srgb, var(--danger) 15%, transparent);
    color: var(--danger);
  }
  .actions {
    display: flex;
    gap: 8px;
    justify-content: flex-end;
    margin-top: 20px;
  }
</style>
