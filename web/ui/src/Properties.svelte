<script>
  import { api, formatDate, formatSize, post, ROOT, typeLabel } from './api.js'
  import Dialog from './Dialog.svelte'

  let { node, onclose, onchange } = $props()

  let policy = $state(node.policy)
  let result = $state('')
  let busy = $state(false)

  const stateLabels = { ready: 'Bei Telegram gespeichert', pending: 'Wird übertragen', failed: 'Fehlgeschlagen' }

  // Older versions stay in the trash until it is emptied.
  let versions = $state([])
  $effect(() => {
    if (node.isDir || node.trashedAt) return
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
    await api(`/nodes/${node.id}`, { method: 'PATCH', body: { policy: Number(policy) } })
    onchange()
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
    <dt>Name</dt><dd>{node.name}</dd>
    <dt>Typ</dt><dd>{typeLabel(node)}</dd>
    {#if node.isDir}
      <dt>Inhalt</dt><dd>{node.fileCount ?? 0} Dateien, {formatSize(node.size)}</dd>
    {:else}
      <dt>Größe</dt><dd>{formatSize(node.size)}</dd>
      <dt>Schutz</dt><dd>{node.encrypted ? 'Verschlüsselt' : 'Unverschlüsselt, in Telegram lesbar'}</dd>
      <dt>Status</dt><dd>{stateLabels[node.state]}</dd>
      <dt>Segmente</dt><dd>{node.segments}</dd>
      {#if node.md5}<dt>MD5</dt><dd class="hash">{node.md5}</dd>{/if}
      {#if node.sha256}<dt>SHA-256</dt><dd class="hash">{node.sha256}</dd>{/if}
    {/if}
    <dt>Geändert</dt><dd>{formatDate(node.mtime)}</dd>
    <dt>Erstellt</dt><dd>{formatDate(node.ctime)}</dd>
  </dl>
  {#if node.isDir}
    <label>
      Uploads in diesem Ordner
      <select bind:value={policy} onchange={savePolicy}>
        {#if node.id !== ROOT}<option value={0}>Wie übergeordneter Ordner</option>{/if}
        <option value={1}>Verschlüsseln</option>
        <option value={2}>Nicht verschlüsseln</option>
      </select>
    </label>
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
            <a href={`/api/nodes/${v.id}/content`} download={v.name}>Laden</a>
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
    gap: 6px 12px;
    margin: 0 0 16px;
  }
  dt {
    color: var(--muted);
  }
  dd {
    margin: 0;
    overflow-wrap: anywhere;
  }
  h3 {
    margin: 18px 0 6px;
    font-size: 14px;
    font-weight: 600;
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
    gap: 12px;
    padding: 4px 0;
  }
  li span {
    flex: 1;
    min-width: 0;
  }
  .hash {
    font: 12px Consolas, monospace;
  }
  label {
    display: grid;
    gap: 4px;
  }
  p {
    margin: 10px 0 0;
  }
</style>
