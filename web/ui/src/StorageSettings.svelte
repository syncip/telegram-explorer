<script>
  // Lists the storages and adds, changes and removes the ones besides Telegram.
  import { untrack } from 'svelte'
  import { api, post } from './api.js'
  import Icon from './Icon.svelte'
  import { forgetStorage, KINDS, rootOf } from './places.js'
  import { loadRemotes, remoteById, remotes } from './storages.svelte.js'

  // start is {add: true} or {edit: id} to begin with a form.
  let { app, start, onconnect, ontelegram, onopen } = $props()

  const CHOICES = ['sftp', 'ftp', 'webdav']
  const EMPTY = { id: 0, name: '', kind: 'sftp', host: '', port: '', url: '', user: '', password: '', key: '', keyPassphrase: '', path: '', tls: 'explicit', auth: 'password', hasPassword: false, hasKey: false }

  let form = $state(null)
  let removing = $state.raw(null)
  let trust = $state.raw(null) // {fingerprint, changed}, waits for a confirmation
  let busy = $state(false)
  let error = $state('')
  let done = $state('')

  const step = $derived(app.telegram?.step)
  const telegramState = $derived(step === 'ready' ? (app.telegram?.user ?? 'Verbunden') : step === 'connecting' ? 'Verbindung wird aufgebaut' : 'Nicht angemeldet')

  function reset() {
    form = removing = trust = null
    error = done = ''
  }
  function add() {
    reset()
    form = { ...EMPTY }
  }
  function edit(r) {
    reset()
    form = { ...EMPTY, ...r, port: r.port ?? '', tls: r.tls ?? '', auth: r.hasKey ? 'key' : 'password' }
  }
  $effect(() =>
    untrack(() => {
      if (start?.add) add()
      const r = start?.edit && remoteById(start.edit)
      if (r) edit(r)
    }),
  )

  const address = (r) => (r.kind === 'webdav' ? r.url.replace(/^https?:\/\//, '') : r.host) + (r.path ? ` · ${r.path}` : '')
  const defaultPort = $derived(form?.kind === 'sftp' ? 22 : form?.tls === 'implicit' ? 990 : 21)
  // The name can stay empty, then the server gives it.
  const guess = $derived.by(() => {
    if (!form) return ''
    const host = form.kind === 'webdav' ? form.url.replace(/^\w+:\/\//, '').split(/[/:]/)[0] : form.host
    return host.trim() || KINDS[form.kind].label
  })
  const plainText = $derived(form && ((form.kind === 'ftp' && !form.tls) || (form.kind === 'webdav' && /^http:\/\//i.test(form.url.trim()))))

  async function save(confirmed) {
    error = ''
    busy = true
    const f = form
    const withKey = f.kind === 'sftp' && f.auth === 'key'
    const body = {
      name: f.name.trim() || guess,
      kind: f.kind,
      user: f.user,
      path: f.path,
      password: withKey ? '' : f.password,
      ...(f.kind === 'webdav' ? { url: f.url } : { host: f.host, port: Number(f.port) || 0 }),
      ...(f.kind === 'ftp' ? { tls: f.tls } : {}),
      ...(withKey ? { key: f.key, keyPassphrase: f.keyPassphrase } : {}),
      ...(confirmed ? { trust: confirmed } : {}),
    }
    try {
      const res = f.id ? await api(`/remotes/${f.id}`, { method: 'PATCH', body }) : await post('/remotes', body)
      if (form !== f) return
      if (res.trust) {
        trust = { fingerprint: res.trust, changed: res.changed }
      } else {
        if (f.id) forgetStorage(f.id)
        await loadRemotes()
        reset()
        done = f.id ? `„${res.remote.name}“ ist gespeichert.` : `„${res.remote.name}“ ist verbunden.`
      }
    } catch (err) {
      if (form !== f) return
      trust = null
      error = err.message
    } finally {
      busy = false
    }
  }

  async function remove() {
    error = ''
    busy = true
    const { id, name } = removing
    try {
      await api(`/remotes/${id}`, { method: 'DELETE' })
      await loadRemotes()
      reset()
      done = `„${name}“ ist entfernt. Die Dateien auf dem Server sind unverändert.`
    } catch (err) {
      error = err.message
    }
    busy = false
  }
</script>

{#if form}
  <button class="back" type="button" onclick={reset}><Icon name="back" size={16} />Alle Speicher</button>
  <h3>{form.id ? `„${remoteById(form.id)?.name ?? form.name}“ bearbeiten` : 'Speicher hinzufügen'}</h3>

  {#if trust}
    <div class="trust" class:alarm={trust.changed} role="alertdialog" aria-label="Server bestätigen">
      <strong>{trust.changed ? 'Der Server weist sich anders aus als bisher' : 'Ist das der richtige Server?'}</strong>
      <p>
        {#if trust.changed}
          Das kommt nach einer Neuinstallation vor, kann aber auch heißen, dass jemand die Verbindung abfängt. Fahre nur fort, wenn du den Grund kennst.
        {:else}
          Vergleiche den Fingerabdruck am besten mit dem, den der Server selbst anzeigt. Danach wird jede Abweichung gemeldet.
        {/if}
      </p>
      <code>{trust.fingerprint}</code>
      <div class="row">
        <button class={trust.changed ? 'destructive' : 'primary'} disabled={busy} onclick={() => save(trust.fingerprint)}>{busy ? 'Wird verbunden …' : 'Vertrauen und speichern'}</button>
        <button class="secondary" onclick={() => (trust = null)}>Zurück</button>
      </div>
    </div>
  {:else}
    <form onsubmit={(e) => { e.preventDefault(); save() }}>
      {#if !form.id}
        <div class="kinds" role="radiogroup" aria-label="Art">
          {#each CHOICES as kind (kind)}
            <label class:on={form.kind === kind}><input type="radio" name="kind" value={kind} bind:group={form.kind} /><Icon name={KINDS[kind].icon} />{KINDS[kind].label}</label>
          {/each}
        </div>
      {/if}

      {#if form.kind === 'webdav'}
        <label>Adresse
          <input bind:value={form.url} required placeholder="https://cloud.example.com/remote.php/dav/files/name" autocomplete="off" autocapitalize="none" spellcheck="false" inputmode="url" />
          <small>Bei Nextcloud steht sie unter Dateien → Einstellungen → WebDAV.</small>
        </label>
      {:else}
        <div class="pair">
          <label>Server<input bind:value={form.host} required placeholder="nas.example.com" autocomplete="off" autocapitalize="none" spellcheck="false" /></label>
          <label class="port">Port<input type="number" min="1" max="65535" bind:value={form.port} placeholder={String(defaultPort)} /></label>
        </div>
      {/if}
      {#if form.kind === 'ftp'}
        <label>Verschlüsselung
          <select bind:value={form.tls}>
            <option value="explicit">TLS (FTPS, empfohlen)</option>
            <option value="implicit">TLS auf eigenem Port (implizit)</option>
            <option value="">Keine</option>
          </select>
        </label>
      {/if}
      {#if plainText}<p class="caution">Ohne Verschlüsselung kann jeder im Netz dazwischen Kennwort und Dateien mitlesen. Das ist nur im eigenen Netz vertretbar.</p>{/if}

      <label>Benutzername<input bind:value={form.user} required={form.kind === 'sftp'} placeholder={form.kind === 'ftp' ? 'leer für anonym' : ''} autocomplete="off" autocapitalize="none" spellcheck="false" /></label>
      {#if form.kind === 'sftp'}
        <label>Anmeldung
          <select bind:value={form.auth}>
            <option value="password">Mit Kennwort</option>
            <option value="key">Mit privatem Schlüssel</option>
          </select>
        </label>
      {/if}
      {#if form.kind === 'sftp' && form.auth === 'key'}
        <label>Privater Schlüssel
          <textarea rows="4" bind:value={form.key} required={!form.hasKey} placeholder={form.hasKey ? 'Gespeichert, leer lassen zum Behalten' : '-----BEGIN OPENSSH PRIVATE KEY-----'} autocomplete="off" spellcheck="false"></textarea>
        </label>
        <label>Passphrase des Schlüssels<input type="password" bind:value={form.keyPassphrase} placeholder="nur falls er eine hat" autocomplete="off" /></label>
      {:else}
        <label>Kennwort<input type="password" bind:value={form.password} placeholder={form.hasPassword ? 'Gespeichert, leer lassen zum Behalten' : ''} autocomplete="new-password" /></label>
      {/if}

      <div class="pair">
        <label>Ordner auf dem Server<input bind:value={form.path} placeholder="Startordner" autocomplete="off" autocapitalize="none" spellcheck="false" /></label>
        <label>Name in der Seitenleiste<input bind:value={form.name} maxlength="40" placeholder={guess} autocomplete="off" /></label>
      </div>

      {#if error}<p class="problem" role="alert">{error}</p>{/if}
      <div class="row">
        <button class="primary" disabled={busy}>{busy ? 'Verbindung wird geprüft …' : form.id ? 'Prüfen und speichern' : 'Verbinden'}</button>
        <button type="button" class="secondary" onclick={reset}>Abbrechen</button>
      </div>
      <p class="hint">Die Zugangsdaten werden mit deiner Passphrase verschlüsselt gespeichert. Dateien liegen auf dem Server so, wie sie sind, ohne Verschlüsselung durch diese Anwendung.</p>
    </form>
  {/if}
{:else}
  <div class="top">
    <h3>Speicher</h3>
    <button class="primary" onclick={add}><Icon name="plus" size={16} />Hinzufügen</button>
  </div>
  {#if done}<p class="done" role="status"><Icon name="check" size={16} />{done}</p>{/if}
  <ul>
    {#if step !== 'off'}
      <li>
        <i class="mark"><Icon name="plane" /></i>
        <div class="what"><strong>Telegram</strong><small class:bad={step !== 'ready' && step !== 'connecting'}>{telegramState}</small></div>
        {#if step === 'ready' || step === 'connecting'}
          <button class="secondary" onclick={ontelegram}>Einstellungen</button>
        {:else}
          <button class="secondary" onclick={onconnect}>Verbinden</button>
        {/if}
      </li>
    {/if}
    {#each remotes() as r (r.id)}
      <li>
        <i class="mark" class:off={r.error}><Icon name={KINDS[r.kind].icon} /></i>
        <button class="what" title="Öffnen" onclick={() => onopen(rootOf(r.id))}>
          <strong>{r.name}</strong>
          <small class:bad={r.error}>{r.error || `${KINDS[r.kind].label} · ${address(r)}`}</small>
        </button>
        <button class="icon" title="Bearbeiten" aria-label="„{r.name}“ bearbeiten" onclick={() => edit(r)}><Icon name="rename" size={17} /></button>
        <button class="icon del" title="Entfernen" aria-label="„{r.name}“ entfernen" onclick={() => { reset(); removing = r }}><Icon name="trash" size={17} /></button>
        {#if removing?.id === r.id}
          <div class="sure" role="alertdialog" aria-label="Speicher entfernen">
            <p>„{r.name}“ entfernen? Die Dateien bleiben auf dem Server. Freigaben daraus und offene Übertragungen enden.</p>
            {#if error}<p class="problem" role="alert">{error}</p>{/if}
            <div class="row">
              <button class="destructive" disabled={busy} onclick={remove}>Entfernen</button>
              <button class="secondary" onclick={() => (removing = null)}>Abbrechen</button>
            </div>
          </div>
        {/if}
      </li>
    {/each}
  </ul>
  {#if remotes().length === 0}
    <p class="hint">Neben Telegram kannst du eigene Server einbinden: per SFTP, FTP oder WebDAV, zum Beispiel ein NAS oder Nextcloud. Sie erscheinen in der Seitenleiste, und Dateien lassen sich zwischen allen Speichern kopieren.</p>
  {/if}
{/if}

<style>
  h3 {
    margin: 0;
    font-size: 15px;
    font-weight: 650;
  }
  p {
    margin: 0;
    max-width: 68ch;
    color: var(--muted);
  }
  .top {
    display: flex;
    align-items: center;
    justify-content: space-between;
    margin-bottom: 14px;
  }
  .back {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    margin: 0 0 12px -6px;
    padding: 4px 8px 4px 6px;
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    color: var(--accent);
    font-weight: 600;
    cursor: pointer;
  }
  .back:hover {
    background: var(--hover);
  }
  ul {
    margin: 0;
    padding: 0;
    list-style: none;
    border: 1px solid var(--line-strong);
    border-radius: var(--radius);
    overflow: hidden;
  }
  li {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 4px;
    padding: 9px 10px 9px 12px;
  }
  li + li {
    border-top: 1px solid var(--line);
  }
  .mark {
    display: grid;
    place-items: center;
    width: 36px;
    height: 36px;
    margin-right: 8px;
    flex: none;
    border-radius: 10px;
    background: var(--accent-soft);
    color: var(--accent);
  }
  .mark.off {
    background: var(--hover);
    color: var(--muted);
  }
  .what {
    display: grid;
    flex: 1;
    min-width: 0;
    padding: 0;
    border: 0;
    background: none;
    text-align: left;
    line-height: 1.35;
  }
  button.what {
    cursor: pointer;
  }
  button.what:hover strong {
    color: var(--accent);
  }
  .what > * {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  small {
    color: var(--muted);
    font-size: 12.5px;
    font-weight: 400;
  }
  small.bad {
    color: var(--danger);
    white-space: normal;
  }
  .del:hover {
    color: var(--danger);
  }
  .sure {
    display: grid;
    gap: 10px;
    flex-basis: 100%;
    margin-top: 8px;
    padding: 12px;
    border-radius: var(--radius);
    background: var(--surface-2);
  }
  form {
    margin-top: 14px;
  }
  .kinds {
    display: grid;
    grid-template-columns: repeat(3, 1fr);
    gap: 8px;
    margin-bottom: 16px;
  }
  .kinds label {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: 9px;
    height: 44px;
    margin: 0;
    border: 1px solid var(--control-line);
    border-radius: var(--radius);
    cursor: pointer;
  }
  .kinds label:hover {
    border-color: var(--accent);
  }
  .kinds label.on {
    border-color: var(--accent);
    background: var(--accent-soft);
    color: var(--accent);
  }
  .kinds label:focus-within {
    box-shadow: 0 0 0 3px var(--ring);
  }
  .kinds input {
    position: absolute;
    opacity: 0;
    pointer-events: none;
  }
  label {
    display: grid;
    gap: 6px;
    margin-bottom: 14px;
    font-weight: 600;
  }
  label :is(input, select, textarea) {
    width: 100%;
    font-weight: 400;
  }
  textarea {
    resize: vertical;
    font: 12px/1.5 var(--mono);
  }
  .pair {
    display: flex;
    gap: 12px;
  }
  .pair label {
    flex: 1;
    min-width: 0;
  }
  .pair .port {
    flex: 0 0 100px;
  }
  .row {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
  }
  .hint {
    margin-top: 16px;
    font-size: 13px;
  }
  .caution,
  .problem,
  .done,
  .trust {
    max-width: none;
    margin-bottom: 14px;
    padding: 10px 14px;
    border: 1px solid var(--warning);
    border-radius: var(--radius);
    background: color-mix(in srgb, var(--warning) 12%, var(--surface));
    color: var(--warning-text);
  }
  .problem {
    border-color: var(--danger);
    background: color-mix(in srgb, var(--danger) 10%, var(--surface));
    color: var(--text);
  }
  .sure .problem {
    margin: 0;
  }
  .done {
    display: flex;
    align-items: center;
    gap: 10px;
    border-color: transparent;
    background: color-mix(in srgb, #2f9e62 12%, var(--surface));
    color: var(--success-text);
  }
  .trust {
    display: grid;
    gap: 12px;
    margin-top: 14px;
    padding: 16px;
    border-color: var(--selected-line);
    background: var(--surface-2);
    color: var(--text);
  }
  .trust.alarm {
    border-color: var(--danger);
  }
  code {
    padding: 10px 12px;
    border: 1px solid var(--line-strong);
    border-radius: var(--radius);
    background: var(--field);
    font: 12.5px/1.5 var(--mono);
    overflow-wrap: anywhere;
    user-select: all;
  }
  @media (max-width: 480px) {
    .pair:not(:has(.port)) {
      flex-direction: column;
      gap: 0;
    }
  }
</style>
