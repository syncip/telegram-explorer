<script>
  // All storages with their folders. Only the rows in view are in the page, so
  // thousands of open folders cost no more than twenty.
  import { tick } from 'svelte'
  import FileIcon from './FileIcon.svelte'
  import Icon from './Icon.svelte'
  import { cancelPrefetch, KINDS, prefetch } from './places.js'
  import { toggle, treeRows } from './tree.svelte.js'

  // onnavigate(id), oncontext(event, row), candrop(event, id) and ondrop(event, id)
  let { storages, currentId, onnavigate, oncontext, candrop, ondrop } = $props()

  const ROW = matchMedia('(pointer: coarse)').matches ? 46 : 32
  const OVER = 6

  let box = $state()
  let top = $state(0)
  let height = $state(400)
  let over = $state(null)
  let focused = $state(null)

  const rows = $derived(treeRows(storages))
  const first = $derived(Math.max(0, Math.min(Math.floor(top / ROW) - OVER, rows.length - 1)))
  const last = $derived(Math.min(rows.length, Math.ceil((top + height) / ROW) + OVER))
  // One row can be reached with Tab, the arrow keys go on from there.
  const tabStop = $derived(rows.some((r) => r.id === focused) ? focused : rows.some((r) => r.id === currentId) ? currentId : rows[0]?.id)

  function intoView(index) {
    const y = index * ROW
    if (y < box.scrollTop) box.scrollTop = y
    else if (y + ROW > box.scrollTop + height) box.scrollTop = y + ROW - height
  }

  let shown = null
  $effect(() => {
    const index = rows.findIndex((r) => r.id === currentId)
    if (index < 0 || shown === currentId || !box) return
    shown = currentId
    intoView(index)
  })

  async function focusRow(index) {
    const row = rows[index]
    if (!row) return
    focused = row.id
    intoView(index)
    top = box.scrollTop
    await tick()
    box.querySelector('[tabindex="0"]')?.focus({ preventScroll: true })
  }

  function onkeydown(e) {
    const at = rows.findIndex((r) => r.id === tabStop)
    const row = rows[at]
    if (!row || e.ctrlKey || e.metaKey || e.altKey) return
    if (e.key === 'ArrowDown') focusRow(at + 1)
    else if (e.key === 'ArrowUp') focusRow(at - 1)
    else if (e.key === 'Home') focusRow(0)
    else if (e.key === 'End') focusRow(rows.length - 1)
    else if (e.key === 'ArrowRight') row.open || row.leaf ? focusRow(at + 1) : toggle(row.id, true)
    else if (e.key === 'ArrowLeft') row.open && !row.leaf ? toggle(row.id, false) : focusRow(rows.findLastIndex((r, i) => i < at && r.depth < row.depth))
    else if (e.key === 'Enter' || e.key === ' ') onnavigate(row.id)
    else return
    e.preventDefault()
    e.stopPropagation()
  }
</script>

<!-- svelte-ignore a11y_interactive_supports_focus -->
<div class="tree" role="tree" aria-label="Speicher und Ordner" bind:this={box} bind:clientHeight={height} onscroll={() => (top = box.scrollTop)} {onkeydown}>
  <div style="height:{rows.length * ROW}px;padding-top:{first * ROW}px">
    {#each rows.slice(first, last) as row (row.id)}
      <!-- svelte-ignore a11y_click_events_have_key_events -->
      <div
        class="row"
        class:active={currentId === row.id}
        class:storage={row.storage}
        class:over={over === row.id}
        style="height:{ROW}px;padding-left:{row.depth * 14}px"
        role="treeitem"
        tabindex={row.id === tabStop ? 0 : -1}
        aria-selected={currentId === row.id}
        aria-expanded={row.leaf ? undefined : row.open}
        aria-level={row.depth + 1}
        title={row.failed ? `${row.node.name}: ${row.failed}` : row.node.name}
        onclick={() => { focused = row.id; onnavigate(row.id) }}
        onpointerenter={(e) => { if (e.pointerType === 'mouse') prefetch(row.id) }}
        onpointerleave={cancelPrefetch}
        oncontextmenu={(e) => oncontext(e, row)}
        ondragover={(e) => { if (candrop(e, row.id)) over = row.id }}
        ondragleave={() => { if (over === row.id) over = null }}
        ondrop={(e) => { over = null; ondrop(e, row.id) }}
      >
        {#if row.leaf}
          <span class="twist"></span>
        {:else}
          <button class="twist" class:open={row.open} tabindex="-1" aria-label={row.open ? 'Zuklappen' : 'Aufklappen'} onclick={(e) => { e.stopPropagation(); toggle(row.id) }}><Icon name="chevron" size={13} /></button>
        {/if}
        {#if row.storage}
          <i class="mark" class:off={row.failed}><Icon name={KINDS[row.storage.kind].icon} size={15} /></i>
        {:else}
          <FileIcon node={row.node} size={18} open={row.open && !row.leaf} />
        {/if}
        <span class="name">{row.node.name}</span>
        {#if row.failed}
          <i class="warn" role="img" aria-label={row.failed}></i>
        {:else if row.storage && row.storage.name.toLowerCase() !== KINDS[row.storage.kind].label.toLowerCase()}
          <small>{KINDS[row.storage.kind].label}</small>
        {/if}
      </div>
    {/each}
  </div>
</div>

<style>
  .tree {
    flex: 1;
    min-height: 60px;
    overflow: auto;
    overflow-x: hidden;
    contain: strict;
  }
  .row {
    display: flex;
    align-items: center;
    gap: 8px;
    padding-right: 8px;
    border-radius: var(--radius);
    cursor: pointer;
    user-select: none;
  }
  .row:hover {
    background: var(--hover);
  }
  .row.active {
    background: var(--selected);
    font-weight: 600;
  }
  .row.over {
    outline: 2px solid var(--accent);
    outline-offset: -2px;
  }
  .row:focus-visible {
    outline: 2px solid var(--accent);
    outline-offset: -2px;
  }
  .row.storage {
    font-weight: 600;
  }
  .twist {
    display: grid;
    place-items: center;
    align-self: stretch;
    width: 22px;
    margin-right: -6px;
    padding: 0;
    flex: none;
    border: 0;
    background: none;
    color: var(--muted);
    cursor: pointer;
  }
  button.twist:hover {
    color: var(--text);
  }
  .twist :global(svg) {
    transition: transform 0.1s;
  }
  .twist.open :global(svg) {
    transform: rotate(90deg);
  }
  .mark {
    display: grid;
    place-items: center;
    width: 24px;
    height: 24px;
    flex: none;
    border-radius: 7px;
    background: var(--accent-soft);
    color: var(--accent);
  }
  .mark.off {
    background: var(--hover);
    color: var(--muted);
  }
  .name {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  small {
    flex: none;
    color: var(--muted);
    font-size: 11.5px;
    font-weight: 400;
  }
  .warn {
    width: 8px;
    height: 8px;
    flex: none;
    border-radius: 50%;
    background: var(--danger);
  }
  @media (pointer: coarse) {
    .twist {
      width: 38px;
    }
  }
</style>
