<script>
  import { api, copyText, formatDate } from './api.js'
  import Icon from './Icon.svelte'
  import { makeId } from './places.js'
  import ShareEdit from './ShareEdit.svelte'
  import { remoteById } from './storages.svelte.js'

  let { version, onerror, onreveal } = $props()
  let shares = $state(null)
  let editing = $state(null)

  async function load() {
    try {
      shares = await api('/shares')
    } catch (err) {
      onerror(err.message)
    }
  }

  async function remove(token) {
    try {
      await api(`/shares/${token}`, { method: 'DELETE' })
      await load()
    } catch (err) {
      onerror(err.message)
    }
  }

  const expired = (s) => (s.expiresAt && s.expiresAt * 1000 < Date.now()) || (s.maxDownloads && s.downloads >= s.maxDownloads)

  $effect(() => {
    version
    load()
  })

  let copied = $state('')
  async function copy(token) {
    try {
      await copyText(link(token))
      copied = token
      setTimeout(() => (copied = ''), 1500)
    } catch (err) {
      onerror(err.message)
    }
  }

  const parentOf = (path) => path.slice(0, path.lastIndexOf('/')) || '/'
  const folderOf = (s) => (s.remote ? [remoteById(s.remote)?.name ?? 'Speicher', ...parentOf(s.path).split('/').filter(Boolean)] : ['Telegram', ...(s.folder ?? [])]).join(' › ')
  const placeOf = (s) => (s.remote ? { folderId: makeId(s.remote, parentOf(s.path)), nodeId: makeId(s.remote, s.path) } : s)
  const guards = (s) => [s.hasPassword && 'Kennwort', s.captcha && 'Bot-Schutz'].filter(Boolean).join(', ') || '–'
  const link = (token) => `${location.origin}/s/${token}`
</script>

{#if shares && shares.length === 0}
  <div class="empty">Noch keine Freigaben. Rechtsklick auf eine Datei und „Teilen“.</div>
{:else if shares}
  <div class="wrap">
    <table>
      <thead><tr><th>Name</th><th>Speicherort</th><th>Status</th><th>Läuft ab</th><th>Downloads</th><th>Schutz</th><th></th></tr></thead>
      <tbody>
        {#each shares as share (share.token)}
          <tr>
            <td class="n" title={share.name}>{share.name}</td>
            <td class="p">
              {#if share.folderId || share.remote}
                <button class="place" title="{folderOf(share)} öffnen und {share.isDir ? 'Ordner' : 'Datei'} markieren" onclick={() => onreveal(placeOf(share))}><Icon name="folder" size={16} /><span>{folderOf(share)}</span></button>
              {:else}
                –
              {/if}
            </td>
            <td><span class="state" class:off={share.trashed || expired(share)}>{share.trashed ? 'Datei im Papierkorb' : expired(share) ? 'Abgelaufen' : 'Aktiv'}</span></td>
            <td>{share.expiresAt ? formatDate(share.expiresAt) : 'Nie'}</td>
            <td>{share.downloads}{share.maxDownloads ? ` / ${share.maxDownloads}` : ''}</td>
            <td>{guards(share)}</td>
            <td class="a">
              <button class="icon" title="Link kopieren" aria-label="Link kopieren" onclick={() => copy(share.token)}><Icon name={copied === share.token ? 'check' : 'copy'} size={17} /></button>
              {#if !share.trashed}<button class="icon" title="Bearbeiten" aria-label="Bearbeiten" onclick={() => (editing = share)}><Icon name="rename" size={17} /></button>{/if}
              <button class="secondary end" title="Freigabe beenden" onclick={() => remove(share.token)}>Beenden</button>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
{/if}

{#if editing}
  <ShareEdit share={editing} onclose={() => (editing = null)} onsaved={() => { editing = null; load() }} />
{/if}

<style>
  .empty {
    display: grid;
    place-items: center;
    min-height: 240px;
    height: 100%;
    padding: 16px;
    text-align: center;
    color: var(--muted);
  }
  .wrap {
    overflow-x: auto;
  }
  table {
    width: 100%;
    min-width: 700px;
    border-collapse: separate;
    border-spacing: 0;
  }
  th {
    height: 38px;
    padding: 0 10px;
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
  table {
    white-space: nowrap;
  }
  td {
    height: 50px;
    padding: 0 10px;
    border-bottom: 1px solid var(--line);
  }
  /* Names and places share what the other columns leave. */
  .n,
  .p {
    max-width: 0;
  }
  td:not(.n, .p) {
    width: 1px;
  }
  .n {
    overflow: hidden;
    text-overflow: ellipsis;
    font-weight: 600;
  }
  .place {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    max-width: 100%;
    height: 34px;
    padding: 0 8px;
    margin-left: -8px;
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    color: var(--accent);
    font: inherit;
    cursor: pointer;
  }
  .place :global(svg) {
    flex: none;
  }
  .place span {
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .place:hover span {
    text-decoration: underline;
  }
  .state {
    display: inline-block;
    padding: 1px 10px;
    border-radius: 99px;
    background: var(--accent-soft);
    color: var(--accent);
    font-size: 12.5px;
    font-weight: 600;
  }
  .state.off {
    background: var(--hover);
    color: var(--muted);
  }
  .a {
    text-align: right;
  }
  .a > * {
    vertical-align: middle;
  }
  .end {
    height: 34px;
    padding: 0 12px;
    margin-left: 4px;
  }
  @media (pointer: coarse) {
    td {
      height: 58px;
    }
    .end,
    .place {
      height: 44px;
    }
  }
</style>
