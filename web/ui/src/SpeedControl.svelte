<script>
  import { formatSize, post } from './api.js'
  import Icon from './Icon.svelte'

  let { speed, onchange, onerror } = $props()
  let open = $state(false)
  let root = $state()

  const MIB = 1 << 20
  const PRESETS = [0, 1, 2, 5, 10, 20, 50, 100].map((n) => n * MIB)
  const DIRECTIONS = [
    { key: 'Down', label: 'Download von Telegram' },
    { key: 'Up', label: 'Upload zu Telegram' },
  ]

  const rate = (n) => `${formatSize(n)}/s`
  const label = (limit) => (limit ? rate(limit) : 'Unbegrenzt')

  async function choose(key, value) {
    const next = { up: speed.limitUp, down: speed.limitDown, [key.toLowerCase()]: value }
    open = false
    try {
      await post('/settings/limits', next)
      onchange()
    } catch (err) {
      onerror(err.message)
    }
  }
</script>

<svelte:window
  onpointerdowncapture={(e) => { if (open && !root.contains(e.target)) open = false }}
  onkeydown={(e) => { if (e.key === 'Escape') open = false }}
/>

<span class="speed" bind:this={root}>
  <button
    class="toggle"
    class:limited={speed.limitUp || speed.limitDown}
    title="Geschwindigkeit zu Telegram. Klicken, um sie zu begrenzen."
    aria-haspopup="menu"
    aria-expanded={open}
    onclick={(e) => { e.stopPropagation(); open = !open }}
  >
    <span title="Download von Telegram">↓ {rate(speed.down)}{speed.limitDown ? ` / ${label(speed.limitDown)}` : ''}</span>
    <span title="Upload zu Telegram">↑ {rate(speed.up)}{speed.limitUp ? ` / ${label(speed.limitUp)}` : ''}</span>
    <Icon name="down" size={12} />
  </button>
  {#if open}
    <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
    <div class="pop" role="menu" tabindex="-1" onclick={(e) => e.stopPropagation()}>
      {#each DIRECTIONS as dir (dir.key)}
        <div class="col">
          <strong>{dir.label}</strong>
          {#each PRESETS as value (value)}
            <button role="menuitemradio" aria-checked={speed[`limit${dir.key}`] === value} class:on={speed[`limit${dir.key}`] === value} onclick={() => choose(dir.key, value)}>
              {label(value)}
            </button>
          {/each}
          {#if !PRESETS.includes(speed[`limit${dir.key}`])}
            <button role="menuitemradio" aria-checked="true" class="on">{label(speed[`limit${dir.key}`])}</button>
          {/if}
        </div>
      {/each}
      <p>Eigene Werte unter Einstellungen → Speicher.</p>
    </div>
  {/if}
</span>

<style>
  .speed {
    position: relative;
    flex: none;
  }
  .toggle {
    display: inline-flex;
    align-items: center;
    gap: 10px;
    height: 28px;
    padding: 0 11px;
    border: 1px solid var(--control-line);
    border-radius: 99px;
    background: var(--surface);
    color: var(--text);
    font-size: 12.5px;
    font-variant-numeric: tabular-nums;
    cursor: pointer;
  }
  .toggle:hover {
    border-color: var(--accent);
    background: var(--accent-soft);
  }
  .toggle.limited {
    border-color: var(--accent);
    color: var(--accent);
    font-weight: 600;
  }
  .pop {
    position: absolute;
    right: 0;
    bottom: calc(100% + 8px);
    z-index: 40;
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 4px 14px;
    width: max-content;
    max-width: calc(100vw - 24px);
    padding: 14px;
    background: var(--surface);
    border: 1px solid var(--line-strong);
    border-radius: var(--radius-l);
    box-shadow: var(--shadow-lg);
    color: var(--text);
    white-space: normal;
  }
  .col {
    display: grid;
    gap: 2px;
    align-content: start;
  }
  strong {
    font-weight: 600;
    margin: 0 10px 6px;
  }
  .col button {
    text-align: left;
    padding: 6px 10px;
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    cursor: pointer;
  }
  .col button:hover {
    background: var(--accent-soft);
  }
  .col button.on {
    background: var(--accent);
    color: var(--on-accent);
    font-weight: 600;
  }
  p {
    grid-column: 1 / -1;
    margin: 8px 10px 0;
    color: var(--muted);
  }
  @media (pointer: coarse) {
    .toggle {
      height: 34px;
      font-size: 13px;
    }
    .col button {
      min-height: 40px;
    }
  }
  @media (max-width: 760px) {
    .pop {
      position: fixed;
      right: 12px;
      bottom: 50px;
    }
  }
</style>
