<script>
  import { copyText, post } from './api.js'
  import Dialog from './Dialog.svelte'
  import Icon from './Icon.svelte'
  import Lifetime from './Lifetime.svelte'

  let { node, onclose } = $props()

  let password = $state('')
  let amount = $state(7)
  let unit = $state(1440)
  let maxDownloads = $state(0)
  let captcha = $state(false)
  let link = $state('')
  let error = $state('')
  let copied = $state(false)
  let busy = $state(false)

  async function create(e) {
    e.preventDefault()
    error = ''
    busy = true
    try {
      const res = await post('/shares', { ...(node.remote ? { ref: node.id } : { nodeId: node.id }), captcha, password, expiresMinutes: unit * Number(amount), maxDownloads: Number(maxDownloads) })
      link = `${location.origin}/s/${res.token}`
    } catch (err) {
      error = err.message
    }
    busy = false
  }

  async function copy() {
    try {
      await copyText(link)
      copied = true
    } catch (err) {
      error = err.message
    }
  }
</script>

<Dialog title="„{node.name}“ teilen" {onclose}>
  {#if link}
    <p>{captcha ? 'Der Link ist bereit. Vor dem Download prüft er, ob ein Mensch ihn öffnet.' : node.isDir ? 'Der Link ist bereit. Wer ihn hat, kann den Ordner als ZIP laden.' : maxDownloads > 0 ? 'Der Link ist bereit. Er führt zu einer Seite mit Download-Knopf, damit Link-Vorschauen das Limit nicht verbrauchen.' : 'Der Link ist bereit. Bilder, Videos und PDFs öffnen sich direkt, andere Dateien starten als Download.'}</p>
    <input readonly value={link} aria-label="Freigabelink" onfocus={(e) => e.target.select()} />
    <div class="actions">
      <button class="primary" onclick={copy}><Icon name={copied ? 'check' : 'copy'} size={16} />{copied ? 'Kopiert' : 'Link kopieren'}</button>
      <button class="secondary" onclick={onclose}>Fertig</button>
    </div>
    {#if error}<p class="err" role="alert">{error}</p>{/if}
  {:else}
    <form onsubmit={create}>
      <Lifetime bind:amount bind:unit />
      <label>Kennwort (optional)<input type="password" bind:value={password} autocomplete="new-password" /></label>
      <label>Maximale Downloads (0 = unbegrenzt)<input type="number" min="0" bind:value={maxDownloads} /></label>
      <label class="check">
        <input type="checkbox" bind:checked={captcha} />
        <span>Schutz vor Bots<small>Prüft vor dem Download, ob ein Mensch am Gerät sitzt. Meist reicht ein Klick, im Zweifel folgt ein kleines Rätsel.</small></span>
      </label>
      {#if maxDownloads > 0}<p class="note">Links mit Limit können abgebrochene Downloads nicht fortsetzen.</p>{/if}
      {#if error}<p class="err" role="alert">{error}</p>{/if}
      <div class="actions">
        <button class="primary" disabled={busy}>Link erstellen</button>
        <button type="button" class="secondary" onclick={onclose}>Abbrechen</button>
      </div>
    </form>
  {/if}
</Dialog>

<style>
  label {
    display: grid;
    gap: 6px;
    margin-bottom: 16px;
    font-weight: 600;
  }
  label input {
    font-weight: 400;
  }
  label.check {
    display: flex;
    align-items: flex-start;
    gap: 11px;
    cursor: pointer;
  }
  label.check input {
    margin-top: 2px;
  }
  small {
    display: block;
    margin-top: 2px;
    color: var(--muted);
    font-size: 13px;
    font-weight: 400;
  }
  p {
    margin: 0 0 14px;
  }
  input[readonly] {
    width: 100%;
  }
  .actions + .err {
    margin-top: 14px;
  }
  .note {
    color: var(--muted);
  }
  .err {
    color: var(--danger);
  }
  .actions {
    display: flex;
    gap: 8px;
    justify-content: flex-end;
    margin-top: 20px;
  }
</style>
