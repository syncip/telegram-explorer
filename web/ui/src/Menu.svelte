<script>
  // One menu for right clicks and for buttons, which it opens below. Entries are
  // {label, icon, action, keys, danger, bold, checked, disabled} or {sep}.
  import Icon from './Icon.svelte'

  let { menu, onclose } = $props()
  let el = $state()

  $effect(() => {
    const { width, height } = el.getBoundingClientRect()
    el.style.left = `${Math.max(8, Math.min(menu.x, innerWidth - width - 8))}px`
    el.style.top = `${Math.max(8, Math.min(menu.y, innerHeight - height - 8))}px`
    if (menu.focus) el.querySelector('button')?.focus()
  })

  export function key(e) {
    if (e.key === 'Escape') {
      onclose()
    } else if (['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(e.key)) {
      e.preventDefault()
      const all = [...el.querySelectorAll('button')]
      const at = all.indexOf(document.activeElement)
      const next = e.key === 'Home' ? 0 : e.key === 'End' ? -1 : e.key === 'ArrowDown' ? (at + 1) % all.length : at <= 0 ? -1 : at - 1
      all.at(next)?.focus()
    }
  }
</script>

<!-- svelte-ignore a11y_click_events_have_key_events -->
<div bind:this={el} class="menu" role="menu" tabindex="-1" onclick={(e) => { if (menu.keep) e.stopPropagation() }} oncontextmenu={(e) => e.preventDefault()}>
  {#if menu.title}<div class="title">{menu.title}</div>{/if}
  {#each menu.entries as entry, i (i)}
    {#if entry.sep}
      <hr />
    {:else}
      <button role={entry.checked ? 'menuitemcheckbox' : 'menuitem'} aria-checked={entry.checked?.()} class:danger={entry.danger} class:bold={entry.bold} onclick={entry.action}>
        {#if entry.checked}
          <span class="mi box" class:on={entry.checked()}>{#if entry.checked()}<Icon name="check" size={13} />{/if}</span>
        {:else}
          <span class="mi"><Icon name={entry.icon} /></span>
        {/if}
        <span class="text">{entry.label}</span>
        {#if entry.keys}<kbd>{entry.keys}</kbd>{/if}
      </button>
    {/if}
  {/each}
</div>

<style>
  .menu {
    position: fixed;
    z-index: 50;
    min-width: 230px;
    max-width: min(320px, calc(100vw - 16px));
    max-height: calc(100vh - 16px);
    max-height: calc(100dvh - 16px);
    overflow: auto;
    padding: 6px;
    background: var(--surface);
    border: 1px solid var(--line-strong);
    border-radius: var(--radius-l);
    box-shadow: var(--shadow-lg);
    outline: none;
  }
  .title {
    padding: 6px 10px 8px;
    font-size: 12.5px;
    font-weight: 600;
    color: var(--muted);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  button {
    display: flex;
    align-items: center;
    gap: 12px;
    width: 100%;
    height: 34px;
    padding: 0 10px;
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    text-align: left;
    white-space: nowrap;
    cursor: pointer;
  }
  button:hover,
  button:focus-visible {
    background: var(--accent-soft);
    outline: none;
  }
  button.danger {
    color: var(--danger);
  }
  button.danger:hover,
  button.danger:focus-visible {
    background: color-mix(in srgb, var(--danger) 13%, var(--surface));
  }
  button.bold {
    font-weight: 650;
  }
  .text {
    flex: 1;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  kbd {
    font: inherit;
    font-size: 12px;
    font-weight: 400;
    color: var(--muted);
  }
  .mi {
    display: inline-flex;
    flex: none;
    color: var(--muted);
  }
  .danger .mi {
    color: inherit;
  }
  .mi.box {
    align-items: center;
    justify-content: center;
    width: 18px;
    height: 18px;
    border: 1px solid var(--control-line);
    border-radius: 5px;
    background: var(--field);
  }
  .mi.box.on {
    border-color: var(--accent);
    background: var(--accent);
    color: var(--on-accent);
  }
  hr {
    border: 0;
    border-top: 1px solid var(--line);
    margin: 6px 4px;
  }
  @media (pointer: coarse) {
    button {
      height: 48px;
    }
    kbd {
      display: none;
    }
  }
  /* On a phone a menu is a sheet at the bottom, within reach of the thumb. */
  @media (pointer: coarse) and (max-width: 760px) {
    .menu {
      inset: auto 8px 8px !important;
      max-width: none;
      box-shadow: 0 0 0 100vmax rgb(8 16 28 / 0.45);
    }
  }
</style>
