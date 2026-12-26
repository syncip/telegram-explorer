<script>
  // The formatting bar of the editor. run(command) applies a command of
  // format.js to the text.
  import * as format from './format.js'
  import Icon from './Icon.svelte'

  let { run, onimage, canAttach } = $props()
  let picker = $state()

  const mac = /Mac|iPhone|iPad/.test(navigator.userAgent)
  const keys = (k) => (mac ? k.replace('Strg', '⌘').replace('Umschalt', '⇧').replace('Alt', '⌥') : k)

  const groups = [
    [
      ['bold', 'Fett', 'Strg+B', format.wrapWith('**')],
      ['italic', 'Kursiv', 'Strg+I', format.wrapWith('*')],
      ['strike', 'Durchgestrichen', 'Strg+Umschalt+X', format.wrapWith('~~')],
      ['marker', 'Hervorheben', 'Strg+Umschalt+H', format.wrapWith('==')],
      ['code', 'Code', 'Strg+E', format.insertCode],
    ],
    [
      ['list', 'Aufzählung', '', format.toggleList('bullet')],
      ['numbers', 'Nummerierte Liste', '', format.toggleList('number')],
      ['task', 'Aufgabe', 'Strg+L', format.toggleList('task')],
      ['quote', 'Zitat', '', format.toggleQuote],
    ],
    [
      ['link', 'Link', 'Strg+K', format.insertLink],
      ['table', 'Tabelle', '', format.insertTable],
      ['rule', 'Trennlinie', '', format.insertRule],
    ],
  ]

  // Taking the focus away would close the keyboard of a phone.
  const keepFocus = (e) => e.preventDefault()

  function level(e) {
    run(format.heading(Number(e.target.value)))
    e.target.value = ''
  }
</script>

<div class="tools" role="toolbar" aria-label="Formatierung">
  <select aria-label="Überschrift" title={keys('Überschrift (Strg+Alt+1 bis 4)')} onchange={level}>
    <option value="" selected disabled hidden>Überschrift</option>
    <option value="1">Überschrift 1</option>
    <option value="2">Überschrift 2</option>
    <option value="3">Überschrift 3</option>
    <option value="4">Überschrift 4</option>
    <option value="0">Normaler Text</option>
  </select>
  {#each groups as group}
    <span class="gap"></span>
    {#each group as [icon, label, key, command]}
      <button class="icon" aria-label={label} title={key ? `${label} (${keys(key)})` : label} onmousedown={keepFocus} onclick={() => run(command)}><Icon name={icon} /></button>
    {/each}
  {/each}
  {#if canAttach}
    <button class="icon" aria-label="Bild oder Datei einfügen" title="Bild oder Datei einfügen" onclick={() => picker.click()}><Icon name="image" /></button>
    <input bind:this={picker} type="file" multiple hidden onchange={() => { onimage([...picker.files]); picker.value = '' }} />
  {/if}
</div>

<style>
  .tools {
    display: flex;
    align-items: center;
    gap: 2px;
    padding: 4px 12px;
    border-bottom: 1px solid var(--line);
    background: var(--surface-2);
    overflow-x: auto;
    scrollbar-width: none;
    flex: none;
  }
  .tools::-webkit-scrollbar {
    display: none;
  }
  select {
    height: 34px;
    width: 128px;
    flex: none;
    font-size: 13px;
  }
  button.icon {
    width: 34px;
    height: 34px;
  }
  .gap {
    flex: none;
    width: 1px;
    height: 22px;
    margin: 0 6px;
    background: var(--line-strong);
  }
  @media (pointer: coarse) {
    select {
      height: 42px;
    }
    button.icon {
      width: 42px;
      height: 42px;
    }
  }
</style>
