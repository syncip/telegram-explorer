<script>
  import { api, formatDate, formatSize, post, ROOT, typeLabel } from './api.js'
  import Dialog from './Dialog.svelte'
  import { folderSize, isRemote, split } from './places.js'
  import { remoteById } from './storages.svelte.js'

  let { node, onclose, onchange } = $props()

  // The tree may still hold an older state of the folder, so ask for the policy.
  let policy = $state(node.policy)
  const remote = isRemote(node.id)
  let info = $state.raw(node)
  let saved = node.policy
  $effect(() => {
    if (!node.isDir || remote) return
    api(`/nodes/${node.id}`)
      .then((answer) => {
        info = answer.node
        policy = saved = answer.node.policy
      })
      .catch(() => {})
  })
  // Other storages do not know how large a folder is, so it is added up.
  let size = $state.raw(null)
  let sizeError = $state('')
  $effect(() => {
    if (!node.isDir || !remote) return
    folderSize(node.id)
      .then((sum) => (size = sum))
      .catch((err) => (sizeError = err.message))
  })
  const count = (n, one, many) => `${n.toLocaleString('de-DE')} ${n === 1 ? one : many}`
  let result = $state('')
  let busy = $state(false)

  const stateLabels = { ready: 'Bei Telegram gespeichert', pending: 'Wird übertragen', failed: 'Fehlgeschlagen' }

  // Older versions stay in the trash until it is emptied.
  let versions = $state([])
  $effect(() => {
    if (node.isDir || node.trashedAt || remote) return
    api(`/nodes/${node.id}/versions`)
      .then((list) => (versions = list))
      .catch(() => {})
  })

  async function restoreVersion(v) {
    if (!confirm(`Version vom ${formatDate(v.mtime)} wiederherstellen? Die jetzige bleibt als ältere Version im Papierkorb.`)) return
    busy = true
    try {
      await post(`/nodes/${node.id}/versions/${v.id}`)
      onchange()
      onclose()
    } catch (err) {
      result = err.message
    } finally {
      busy = false
    }
  }

  async function savePolicy() {
    try {
      await api(`/nodes/${node.id}`, { method: 'PATCH', body: { policy: Number(policy) } })
      saved = policy
      result = 'Gespeichert.'
      onchange()
    } catch (err) {
      policy = saved
      result = err.message
    }
  }

  async function verify(deep) {
    busy = true
    try {
      await post('/verify', { ids: [node.id], deep })
      result = 'Prüfung läuft. Fortschritt und Ergebnis stehen bei den Übertragungen und in der Spalte „Zustand“.'
    } catch (err) {
      result = `Prüfung fehlgeschlagen: ${err.message}`
    } finally {
      busy = false
    }
  }
</script>

<Dialog title="Eigenschaften" {onclose}>
  <dl>
    <dt>Name</dt><dd>{node.name || 'Telegram'}</dd>
    <dt>Typ</dt><dd>{typeLabel(node)}</dd>
    {#if remote}
      <dt>Speicher</dt><dd>{remoteById(split(node.id).remote)?.name}</dd>
      <dt>Pfad</dt><dd>{split(node.id).path}</dd>
      {#if node.isDir}
        <dt>Inhalt</dt><dd>{#if size}{size.complete ? '' : 'Mindestens '}{count(size.files, 'Datei', 'Dateien')}, {count(size.folders, 'Ordner', 'Ordner')}, {formatSize(size.size)}{:else}{sizeError || 'Wird gezählt …'}{/if}</dd>
      {:else}
        <dt>Größe</dt><dd>{formatSize(node.size)}</dd>
      {/if}
    {:else if node.isDir}
      <dt>Inhalt</dt><dd>{count(info.fileCount ?? 0, 'Datei', 'Dateien')}, {formatSize(info.size ?? 0)}</dd>
    {:else}
      <dt>Größe</dt><dd>{formatSize(node.size)}</dd>
      <dt>Schutz</dt><dd>{node.encrypted ? 'Verschlüsselt' : 'Unverschlüsselt, in Telegram lesbar'}</dd>
      <dt>Status</dt><dd>{stateLabels[node.state]}</dd>
      <dt>Segmente</dt><dd>{node.segments}</dd>
      {#if node.md5}<dt>MD5</dt><dd class="hash">{node.md5}</dd>{/if}
      {#if node.sha256}<dt>SHA-256</dt><dd class="hash">{node.sha256}</dd>{/if}
    {/if}
    {#if info.mtime}<dt>Geändert</dt><dd>{formatDate(info.mtime)}</dd>{/if}
    {#if info.ctime}<dt>Erstellt</dt><dd>{formatDate(info.ctime)}</dd>{/if}
  </dl>
  {#if remote}
    <!-- Checks, versions and encryption only exist at Telegram. -->
  {:else if node.isDir}
    <label>
      Uploads in diesem Ordner
      <select bind:value={policy} onchange={savePolicy}>
        {#if node.id !== ROOT}<option value={0}>Wie übergeordneter Ordner</option>{/if}
        <option value={1}>Verschlüsseln</option>
        <option value={2}>Nicht verschlüsseln</option>
      </select>
    </label>
    {#if result}<p role="status">{result}</p>{/if}
  {:else}
    <div class="checks">
      <button class="secondary" disabled={busy} title="Prüft ohne Download, ob die Datei noch bei Telegram liegt" onclick={() => verify(false)}>Datei prüfen</button>
      <button class="secondary" disabled={busy} title="Lädt die Datei herunter und vergleicht die Prüfsummen" onclick={() => verify(true)}>Inhalt prüfen</button>
    </div>
    {#if result}<p role="status">{result}</p>{/if}
    {#if versions.length}
      <h3>Ältere Versionen</h3>
      <ul>
        {#each versions as v (v.id)}
          <li>
            <span>{formatDate(v.mtime)}, {formatSize(v.size)}</span>
            <a class="button secondary" href={`/api/nodes/${v.id}/content`} download={v.name}>Laden</a>
            <button class="secondary" disabled={busy} onclick={() => restoreVersion(v)}>Wiederherstellen</button>
          </li>
        {/each}
      </ul>
      <p>Ältere Versionen werden 30 Tage nach dem Ersetzen gelöscht, oder wenn du den Papierkorb leerst.</p>
    {/if}
  {/if}
</Dialog>

<style>
  .checks {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
  }
  dl {
    display: grid;
    grid-template-columns: 90px 1fr;
    gap: 9px 14px;
    margin: 0 0 20px;
  }
  dt {
    color: var(--muted);
  }
  dd {
    margin: 0;
    font-weight: 500;
    overflow-wrap: anywhere;
  }
  h3 {
    margin: 22px 0 8px;
    font-size: 15px;
    font-weight: 650;
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
    max-height: 220px;
    overflow: auto;
  }
  li {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px;
    padding: 8px 0;
    border-top: 1px solid var(--line);
  }
  li span {
    flex: 1 0 150px;
    min-width: 0;
  }
  li :is(a, button):is(.secondary) {
    height: 34px;
    padding: 0 12px;
  }
  .hash {
    font: 12px/1.6 Consolas, monospace;
  }
  label {
    display: grid;
    gap: 6px;
    font-weight: 600;
  }
  select {
    font-weight: 400;
  }
  p {
    margin: 12px 0 0;
    color: var(--muted);
  }
</style>
