<script>
  import FileIcon from './FileIcon.svelte'
  import Icon from './Icon.svelte'
  import { isApp, send } from './native.js'
  import Tree from './Tree.svelte'

  let { app, storages, currentId, mode, stats, hasTrash, open = $bindable(false), onmode, onsettings, onadd, onlock, onlogout, ...tree } = $props()
</script>

{#snippet link(id, icon, label, count, warm)}
  <button class="link" class:active={mode === id} aria-current={mode === id ? 'page' : undefined} onpointerenter={warm} onclick={() => onmode(id)}>
    <Icon name={icon} /><span>{label}</span>{#if count}<b>{count}</b>{/if}
  </button>
{/snippet}

{#if open}
  <button class="scrim" aria-label="Menü schließen" onclick={() => (open = false)}></button>
{/if}
<aside class:open aria-label="Navigation">
  <div class="brand">
    <FileIcon node={{ isDir: true }} size={24} open />
    <strong>Telegram Explorer</strong>
    <button class="icon only-narrow" aria-label="Menü schließen" onclick={() => (open = false)}><Icon name="close" /></button>
  </div>

  <div class="head">
    <h2>Speicher</h2>
    <button class="icon" title="Speicher hinzufügen" aria-label="Speicher hinzufügen" onclick={onadd}><Icon name="plus" size={16} /></button>
  </div>
  <Tree {storages} currentId={mode === 'files' ? currentId : null} {...tree} />

  <div class="links">
    {@render link('shares', 'link', 'Freigaben', stats?.shares)}
    {#if hasTrash}{@render link('trash', 'trash', 'Papierkorb', stats?.trashFiles)}{/if}
    {@render link('logs', 'history', 'Protokoll')}
    <button class="link" onclick={onsettings}><Icon name="settings" /><span>Einstellungen</span></button>
    {#if isApp}
      <button class="link" onclick={() => send({ type: 'lock' })}><Icon name="phone" /><span>App sperren</span></button>
      <button class="link" onclick={() => send({ type: 'appSettings' })}><Icon name="settings" /><span>App-Einstellungen</span></button>
    {/if}
  </div>

  <div class="account">
    <i aria-hidden="true">{(app.username ?? '?').slice(0, 1).toUpperCase()}</i>
    <strong title={app.username}>{app.username}</strong>
    <button class="icon" title="Tresor sperren" aria-label="Tresor sperren" onclick={onlock}><Icon name="lock" size={17} /></button>
    <button class="icon" title="Abmelden" aria-label="Abmelden" onclick={onlogout}><Icon name="logout" size={17} /></button>
  </div>
</aside>

<style>
  aside {
    width: 256px;
    flex: none;
    display: flex;
    flex-direction: column;
    min-height: 0;
    padding: 0 10px 10px;
    background: var(--surface);
    border-right: 1px solid var(--line-strong);
  }
  .only-narrow {
    display: none !important;
  }
  .brand {
    display: flex;
    align-items: center;
    gap: 10px;
    height: 56px;
    padding: 0 6px;
    flex: none;
  }
  .brand strong {
    flex: 1;
    font-size: 15.5px;
    font-weight: 700;
    letter-spacing: -0.01em;
  }
  .head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 0 2px 2px 8px;
    flex: none;
  }
  h2 {
    margin: 0;
    font-size: 12px;
    font-weight: 600;
    color: var(--muted);
  }
  .head .icon {
    width: 28px;
    height: 28px;
    color: var(--muted);
  }
  .links {
    display: grid;
    gap: 1px;
    margin-top: 8px;
    padding-top: 8px;
    border-top: 1px solid var(--line);
    flex: none;
  }
  .link {
    display: flex;
    align-items: center;
    gap: 11px;
    width: 100%;
    height: 34px;
    padding: 0 9px;
    border: 0;
    border-radius: var(--radius);
    background: none;
    text-align: left;
    cursor: pointer;
  }
  .link > :global(svg) {
    color: var(--muted);
    flex: none;
  }
  .link span {
    flex: 1;
  }
  .link:hover {
    background: var(--hover);
  }
  .link.active {
    background: var(--selected);
    font-weight: 600;
  }
  .link:focus-visible {
    outline-offset: -2px;
  }
  b {
    color: var(--muted);
    font-size: 12px;
    font-weight: 600;
    font-variant-numeric: tabular-nums;
  }
  .account {
    display: flex;
    align-items: center;
    gap: 4px;
    margin-top: 8px;
    padding: 8px 0 0 6px;
    border-top: 1px solid var(--line);
    flex: none;
  }
  .account i {
    display: grid;
    place-items: center;
    width: 28px;
    height: 28px;
    margin-right: 5px;
    flex: none;
    border-radius: 50%;
    background: var(--accent);
    color: var(--on-accent);
    font-size: 13px;
    font-style: normal;
    font-weight: 700;
  }
  .account strong {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-weight: 600;
  }
  .account .icon {
    color: var(--muted);
  }
  .account .icon:hover {
    color: var(--text);
  }
  .scrim {
    position: fixed;
    inset: 0;
    z-index: 35;
    border: 0;
    background: rgb(8 16 28 / 0.5);
  }
  @media (max-width: 760px) {
    .only-narrow {
      display: inline-grid !important;
    }
    aside {
      position: fixed;
      inset: 0 auto 0 0;
      z-index: 40;
      width: min(310px, 86vw);
      border-radius: 0 var(--radius-l) var(--radius-l) 0;
      box-shadow: var(--shadow-lg);
      transform: translateX(-105%);
      visibility: hidden;
      transition:
        transform 0.16s ease-out,
        visibility 0.16s;
    }
    aside.open {
      transform: none;
      visibility: visible;
    }
  }
  @media (pointer: coarse) {
    .link {
      height: 46px;
      gap: 14px;
    }
    .head .icon {
      width: 44px;
      height: 44px;
    }
  }
</style>
