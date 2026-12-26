<script>
  // Older versions of the open file, compared with the text in the editor.
  import { api, formatDate, formatSize, post } from './api.js'
  import Dialog from './Dialog.svelte'

  let { node, text, lib, onclose } = $props()

  const LIMIT = 1 << 20
  let versions = $state(null)
  let picked = $state(null)
  let host = $state()
  let message = $state('')
  let same = $state(false)
  let busy = $state(false)

  $effect(() => {
    api(`/nodes/${node.id}/versions`)
      .then((list) => {
        versions = list
        picked = list[0] ?? null
      })
      .catch((err) => (message = err.message))
  })

  $effect(() => {
    if (!picked || !host) return
    let stop = null
    let gone = false
    same = false
    message = ''
    if (picked.size > LIMIT) {
      message = 'Zu groß für den Vergleich.'
      return
    }
    fetch(`/api/nodes/${picked.id}/content`)
      .then(async (res) => {
        if (!res.ok) throw new Error(`Fehler ${res.status}`)
        const old = (await res.text()).replace(/\r\n?/g, '\n')
        if (gone) return
        same = old === text
        if (!same) stop = lib.showDiff(host, old, text)
      })
      .catch((err) => !gone && (message = err.message))
    return () => {
      gone = true
      stop?.()
    }
  })

  async function restore() {
    busy = true
    try {
      await post(`/nodes/${node.id}/versions/${picked.id}`)
      onclose()
    } catch (err) {
      message = err.message
    }
    busy = false
  }
</script>

<Dialog title="Ältere Versionen" size="large" {onclose}>
  <div class="history">
    {#if versions && !versions.length}
      <p>Von dieser Datei gibt es noch keine älteren Versionen.</p>
    {:else if versions}
      <ul>
        {#each versions as v (v.id)}
          <li>
            <button class:on={picked?.id === v.id} aria-pressed={picked?.id === v.id} onclick={() => (picked = v)}>
              <span>{formatDate(v.mtime)}</span><small>{formatSize(v.size)}</small>
            </button>
          </li>
        {/each}
      </ul>
      <section>
        <p>Rot stand in der alten Version, Grün ist seitdem dazugekommen.</p>
        <div class="diff" bind:this={host}></div>
        {#if same}<p>Diese Version hat denselben Text wie jetzt.</p>{/if}
        {#if message}<p role="alert">{message}</p>{/if}
        <footer>
          <button class="primary" disabled={busy || same || !picked} onclick={restore}>Diese Version wiederherstellen</button>
        </footer>
      </section>
    {:else}
      <p>{message || 'Wird geladen …'}</p>
    {/if}
  </div>
</Dialog>

<style>
  .history {
    display: flex;
    height: 100%;
  }
  ul {
    flex: none;
    width: 190px;
    margin: 0;
    padding: 8px;
    list-style: none;
    overflow: auto;
    border-right: 1px solid var(--line);
  }
  li button {
    display: flex;
    flex-direction: column;
    width: 100%;
    padding: 8px 10px;
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    text-align: left;
    cursor: pointer;
  }
  li button:hover {
    background: var(--hover);
  }
  li button.on {
    background: var(--selected);
  }
  small,
  p {
    color: var(--muted);
  }
  p {
    margin: 12px 16px;
  }
  section {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
  }
  .diff {
    flex: 1;
    min-height: 0;
    overflow: auto;
  }
  .diff :global(.cm-content) {
    padding: 8px 0;
  }
  footer {
    display: flex;
    justify-content: flex-end;
    padding: 12px 16px;
    border-top: 1px solid var(--line);
  }
  @media (max-width: 700px) {
    .history {
      flex-direction: column;
    }
    ul {
      display: flex;
      width: auto;
      border-right: 0;
      border-bottom: 1px solid var(--line);
    }
    li {
      flex: none;
    }
    section {
      min-height: 0;
    }
  }
</style>
