<script>
  import Icon from './Icon.svelte'

  let { title, onclose, wide = false, size = '', children } = $props()
  let dialog = $state()

  $effect(() => {
    dialog.showModal()
  })

  // Pressing Escape twice closes a dialog without a cancel event the page could
  // stop. The owner has to hear of it, or it would think the dialog is still open.
  let told = false
  function closed() {
    if (!told) onclose()
  }
  $effect(() => () => (told = true))
</script>

<dialog bind:this={dialog} class={wide ? 'wide' : size} oncancel={(e) => { if (e.target !== dialog) return; e.preventDefault(); onclose() }} onclose={(e) => { if (e.target === dialog) closed() }} aria-label={title}>
  <header>
    <h2>{title}</h2>
    <button class="icon" aria-label="Schließen" onclick={onclose}><Icon name="close" size={16} /></button>
  </header>
  <div class="body">{@render children()}</div>
</dialog>

<style>
  dialog {
    width: min(460px, calc(100vw - 24px));
    max-height: calc(100vh - 32px);
    max-height: calc(100dvh - 32px);
    padding: 0;
    border: 1px solid var(--line-strong);
    border-radius: var(--radius-l);
    background: var(--surface);
    color: var(--text);
    box-shadow: var(--shadow-lg);
    overflow: hidden;
  }
  dialog[open] {
    display: flex;
    flex-direction: column;
  }
  dialog.wide {
    width: min(960px, calc(100vw - 24px));
  }
  dialog.large {
    width: min(820px, calc(100vw - 24px));
    height: min(680px, calc(100vh - 32px));
    height: min(680px, calc(100dvh - 32px));
  }
  dialog.large .body {
    flex: 1;
    min-height: 0;
    padding: 0;
    overflow: hidden;
  }
  dialog::backdrop {
    background: rgb(8 16 28 / 0.5);
  }
  header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 12px 12px 12px 22px;
    gap: 12px;
    border-bottom: 1px solid var(--line);
    flex: none;
  }
  h2 {
    margin: 0;
    font-size: 17px;
    font-weight: 650;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .body {
    padding: 18px 22px 22px;
    overflow: auto;
  }
</style>
