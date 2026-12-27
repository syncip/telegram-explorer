<script>
  // The content of a folder as a table or as large icons. Every row has the same
  // height, so only the ones in view are in the page, however many files there are.
  import { COLUMNS, fitting, labelOf, prefs, savePrefs, widthOf } from './columns.svelte.js'
  import FileIcon from './FileIcon.svelte'
  import Icon from './Icon.svelte'
  import { cancelPrefetch, prefetch } from './places.js'

  let {
    nodes,
    pending = [], // unfinished uploads, shown behind the files
    view,
    sort,
    selected,
    cut,
    telegram, // whether the columns that only exist there make sense
    trash = false,
    draggable = false,
    perRow = $bindable(1),
    onsort,
    onpick,
    onopen,
    onmenu,
    oncolumns,
    ondragstart,
    candrop,
    ondropon,
    pendingText,
    pendingActions,
  } = $props()

  const coarse = matchMedia('(pointer: coarse)').matches
  const NAME = 220
  const HEAD = 36
  const GAP = 8
  const PAD = 12
  const TILE = 132
  const TILE_HEIGHT = coarse ? 172 : 164
  const OVER = 8

  let box = $state()
  let top = $state(0)
  let height = $state(600)
  let width = $state(800)
  let over = $state(null)

  const icons = $derived(view === 'icons')
  const narrow = $derived(width < 620)
  const columns = $derived(narrow ? COLUMNS.filter((c) => c.key === 'size') : fitting(width, NAME, telegram))
  const tableWidth = $derived(columns.reduce((sum, c) => sum + widthOf(c), NAME))
  // With previews in the list all rows get taller, so that the names stay in line.
  const thumbs = $derived(nodes.some((n) => n.thumb))
  const rowHeight = $derived(coarse ? 56 : thumbs ? 52 : 38)
  const step = $derived(icons ? TILE_HEIGHT + GAP : rowHeight)
  const across = $derived(icons ? Math.max(1, Math.floor((width - 2 * PAD + GAP) / (TILE + GAP))) : 1)
  $effect(() => {
    perRow = across
  })

  const count = $derived(nodes.length + pending.length)
  const lines = $derived(Math.ceil(count / across))
  const firstLine = $derived(Math.max(0, Math.min(Math.floor(top / step) - OVER, lines - 1)))
  const lastLine = $derived(Math.min(lines, Math.ceil((top + height) / step) + OVER))
  const from = $derived(firstLine * across)
  const to = $derived(lastLine * across)
  const seen = $derived(nodes.slice(from, to))
  const seenPending = $derived(to > nodes.length ? pending.slice(Math.max(0, from - nodes.length), to - nodes.length) : [])

  export const scrollTop = () => box?.scrollTop ?? 0
  export function scrollTo(y) {
    if (!box) return
    box.scrollTop = y
    top = box.scrollTop
  }
  export function show(index, center = false) {
    if (!box || index < 0) return
    const head = icons ? PAD : HEAD
    const y = head + Math.floor(index / across) * step
    if (center) scrollTo(y - (box.clientHeight - step) / 2)
    else if (y - head < box.scrollTop) scrollTo(y - head)
    else if (y + step > box.scrollTop + box.clientHeight) scrollTo(y + step - box.clientHeight)
  }

  function resize(e, col) {
    e.preventDefault()
    e.stopPropagation()
    const startX = e.clientX
    const start = widthOf(col)
    const move = (ev) => (prefs.widths[col.key] = Math.max(50, start + ev.clientX - startX))
    const up = () => {
      removeEventListener('pointermove', move)
      removeEventListener('pointerup', up)
      savePrefs()
    }
    addEventListener('pointermove', move)
    addEventListener('pointerup', up)
  }

  // The handlers sit on the container: one for all rows, which find their file
  // through its position.
  const nodeAt = (e) => nodes[Number(e.target.closest?.('[data-i]')?.dataset.i ?? -1)]
  function ondragover(e) {
    const node = nodeAt(e)
    over = node?.isDir && candrop(e, node.id) ? node.id : null
  }
</script>

{#snippet head(key, label)}
  <button onclick={() => onsort(key)}>
    <span>{label}</span>{#if sort.key === key}<i class="arrow" class:desc={sort.dir < 0}><Icon name="up" size={13} /></i>{/if}
  </button>
{/snippet}

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
<div
  class="scroll"
  bind:this={box}
  bind:clientHeight={height}
  bind:clientWidth={width}
  style="--row:{rowHeight}px;--tile:{TILE_HEIGHT}px"
  onscroll={() => (top = box.scrollTop)}
  onclick={(e) => { const n = nodeAt(e); if (n || !e.target.closest('th, .tmp')) onpick(e, n) }}
  ondblclick={(e) => { const n = nodeAt(e); if (n) onopen(n) }}
  oncontextmenu={(e) => { if (!e.target.closest('thead')) onmenu(e, nodeAt(e)) }}
  onpointerover={(e) => { const n = e.pointerType === 'mouse' && nodeAt(e); n?.isDir && !trash ? prefetch(n.id) : cancelPrefetch() }}
  onpointerleave={cancelPrefetch}
  ondragstart={(e) => { const n = nodeAt(e); if (n) ondragstart(e, n) }}
  {ondragover}
  ondragleave={() => (over = null)}
  ondrop={(e) => { const n = nodeAt(e); over = null; if (n?.isDir) ondropon(e, n.id) }}
>
  {#if icons}
    <div class="grid" style="grid-template-columns:repeat({across}, minmax(0, 1fr));height:{2 * PAD + lines * step - GAP}px;padding-top:{PAD + firstLine * step}px">
      {#each seen as node, i (node.id)}
        <button
          class="tile"
          data-i={from + i}
          class:selected={selected.has(node.id)}
          class:cut={cut?.has(node.id)}
          class:over={over === node.id}
          aria-pressed={selected.has(node.id)}
          {draggable}
          title={node.name}
        >
          <span class="media"><FileIcon {node} size={node.thumb ? 88 : 60} thumb /></span>
          <span class="caption">{node.name}</span>
          {#if node.shared}<i class="shared corner" title="Wird geteilt"><Icon name="link" size={15} /></i>{/if}
        </button>
      {/each}
      {#each seenPending as row (row.key)}
        <div class="tile tmp" title={pendingText(row)}>
          <FileIcon node={{ name: row.name, isDir: false }} size={48} />
          <span class="caption one">{row.name}</span>
          <progress max={row.size || 1} value={row.received}></progress>
          {@render pendingActions(row)}
        </div>
      {/each}
    </div>
  {:else}
    <table style="min-width:{narrow ? 0 : tableWidth}px" aria-rowcount={count + 1}>
      <thead>
        <tr oncontextmenu={oncolumns}>
          <th aria-sort={sort.key === 'name' ? (sort.dir > 0 ? 'ascending' : 'descending') : undefined}>{@render head('name', 'Name')}</th>
          {#each columns as col (col.key)}
            <th class:right={col.right} style="width:{widthOf(col)}px" aria-sort={sort.key === col.key ? (sort.dir > 0 ? 'ascending' : 'descending') : undefined}>
              {@render head(col.key, labelOf(col, trash))}
              <span class="grip" onpointerdown={(e) => resize(e, col)}></span>
            </th>
          {/each}
        </tr>
      </thead>
      <tbody>
        {#if from > 0}<tr class="space" aria-hidden="true" style="height:{from * rowHeight}px"></tr>{/if}
        {#each seen as node, i (node.id)}
          <tr data-i={from + i} aria-rowindex={from + i + 2} aria-selected={selected.has(node.id)} class:selected={selected.has(node.id)} class:cut={cut?.has(node.id)} class:over={over === node.id} {draggable}>
            <td class="c-name">
              <div class="cell">
                <span class="pic" class:wide={thumbs}><FileIcon {node} size={node.thumb ? 40 : 20} thumb /></span><span class="label" title={node.name}>{node.name}</span>
                {#if node.shared}<i class="shared" title="Wird geteilt"><Icon name="link" size={15} /></i>{/if}
              </div>
            </td>
            {#each columns as col (col.key)}
              {@const text = col.text(node)}
              <td class:right={col.right} class:mono={col.mono} class:bad={col.key === 'state' && (node.verifyStatus === 'bad' || node.state === 'failed')} title={text}>{text}</td>
            {/each}
          </tr>
        {/each}
        {#each seenPending as row (row.key)}
          <tr class="tmp">
            <td class="c-name" colspan={narrow ? columns.length + 1 : 1}>
              <div class="cell">
                <span class="pic" class:wide={thumbs}><FileIcon node={{ name: row.name, isDir: false }} size={20} /></span><span class="label" title={row.name}>{row.name}</span>
                {#if narrow || !columns.length}{@render pendingActions(row)}{/if}
              </div>
            </td>
            {#if !narrow && columns.length}
              <td colspan={columns.length}>
                <div class="tmp-line">
                  <progress max={row.size || 1} value={row.received}></progress>
                  <span class="tmp-text" title={pendingText(row)}>{pendingText(row)}</span>
                  {@render pendingActions(row)}
                </div>
              </td>
            {/if}
          </tr>
        {/each}
        {#if to < count}<tr class="space" aria-hidden="true" style="height:{(count - to) * rowHeight}px"></tr>{/if}
      </tbody>
    </table>
  {/if}
</div>

<style>
  .scroll {
    height: 100%;
    overflow: auto;
    /* The browser must not correct the position while rows come and go. */
    overflow-anchor: none;
    contain: strict;
  }
  table {
    width: 100%;
    border-collapse: separate;
    border-spacing: 0;
    table-layout: fixed;
  }
  th {
    position: sticky;
    top: 0;
    z-index: 1;
    height: 36px;
    background: var(--surface-2);
    border-bottom: 1px solid var(--line-strong);
    text-align: left;
    font-weight: 600;
    color: var(--muted);
    padding: 0;
  }
  th button {
    display: flex;
    align-items: center;
    gap: 5px;
    width: 100%;
    height: 35px;
    padding: 0 12px;
    border: 0;
    background: none;
    color: inherit;
    font-size: 13px;
    font-weight: 600;
    cursor: pointer;
    white-space: nowrap;
    overflow: hidden;
  }
  th button span {
    overflow: hidden;
    text-overflow: ellipsis;
  }
  th button:hover {
    color: var(--text);
    background: var(--hover);
  }
  th button:focus-visible {
    outline-offset: -3px;
  }
  th:first-child button {
    padding-left: 16px;
  }
  th.right button {
    justify-content: flex-end;
  }
  .arrow {
    display: inline-flex;
    flex: none;
    color: var(--accent);
  }
  .arrow.desc {
    transform: rotate(180deg);
  }
  .grip {
    position: absolute;
    top: 0;
    right: -4px;
    width: 9px;
    height: 100%;
    cursor: col-resize;
    z-index: 2;
    touch-action: none;
  }
  .grip::after {
    content: '';
    position: absolute;
    inset: 10px 4px;
    background: var(--line-strong);
  }
  .grip:hover::after {
    inset: 4px 3px;
    background: var(--accent);
  }
  /* The last handle would otherwise stick out and cause a scrollbar. */
  th:last-child .grip {
    right: 0;
  }
  td {
    height: var(--row);
    padding: 0 12px;
    border-bottom: 1px solid var(--line);
    color: var(--muted);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  td.right {
    text-align: right;
    font-variant-numeric: tabular-nums;
  }
  td.mono {
    font: 12px var(--mono);
  }
  td.bad {
    color: var(--danger);
    font-weight: 600;
  }
  td.c-name {
    padding-left: 16px;
    color: var(--text);
  }
  tr {
    cursor: default;
  }
  tbody tr:not(.space):hover {
    background: var(--hover);
  }
  tr.selected,
  tbody tr.selected:hover {
    background: var(--selected);
  }
  tr.selected td {
    border-bottom-color: var(--selected-line);
    color: var(--text);
  }
  tr.selected td.c-name {
    box-shadow: inset 3px 0 0 var(--accent);
  }
  .cut {
    opacity: 0.5;
  }
  .over,
  tbody tr.over:hover {
    outline: 2px solid var(--accent);
    outline-offset: -2px;
    background: var(--accent-soft);
  }
  .cell {
    display: flex;
    align-items: center;
    gap: 11px;
    min-width: 0;
  }
  .pic {
    display: flex;
    flex: none;
    justify-content: center;
  }
  .pic.wide {
    width: 40px;
  }
  .label {
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .shared {
    display: inline-flex;
    flex: none;
    color: var(--accent);
    font-style: normal;
  }
  .shared.corner {
    position: absolute;
    top: 7px;
    right: 7px;
    padding: 4px;
    border-radius: 50%;
    background: var(--accent-soft);
  }
  .grid {
    display: grid;
    grid-auto-rows: var(--tile);
    gap: 8px;
    padding: 0 12px;
    align-content: start;
  }
  .tile {
    position: relative;
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 7px;
    padding: 11px 8px 0;
    border: 1px solid transparent;
    border-radius: var(--radius-l);
    background: none;
    cursor: default;
    min-width: 0;
    overflow: hidden;
  }
  .tile .media {
    display: flex;
    align-items: center;
    justify-content: center;
    width: 88px;
    height: 88px;
    flex: none;
  }
  .tile:hover {
    background: var(--hover);
    border-color: var(--line-strong);
  }
  .tile.selected {
    background: var(--selected);
    border-color: var(--accent);
  }
  .caption {
    max-width: 100%;
    overflow: hidden;
    display: -webkit-box;
    -webkit-line-clamp: 2;
    line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow-wrap: anywhere;
    text-align: center;
  }
  .caption.one {
    -webkit-line-clamp: 1;
    line-clamp: 1;
  }
  .tmp {
    color: var(--muted);
  }
  .tmp progress {
    width: 110px;
    flex: none;
  }
  .tile.tmp progress {
    width: 100%;
  }
  .tmp-line {
    display: flex;
    align-items: center;
    gap: 10px;
  }
  .tmp-text {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
  }
</style>
