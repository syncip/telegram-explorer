<script>
  import { api, ApiError, post } from './api.js'
  import { isApp, onMessage, send } from './native.js'

  let { state: app, onchange } = $props()

  let f = $state({ setupCode: '', username: '', password: '', passphrase: '', passphrase2: '', code: '', phone: '', tgCode: '', tgPassword: '' })
  let error = $state('')
  let busy = $state(false)
  // Setup can also take over a full backup from another server.
  let restoring = $state(false)
  let backupFile = $state(null)
  let progress = $state('')
  let force = $state(false)

  const CHUNK = 16 << 20

  async function restoreBackup() {
    if (!backupFile) throw new Error('Bitte die Backup-Datei auswählen')
    const code = f.setupCode.trim()
    let offset = 0
    while (offset < backupFile.size) {
      progress = `Lade hoch … ${Math.floor((offset / backupFile.size) * 100)} %`
      try {
        const res = await api('/restore/upload', {
          method: 'POST',
          raw: true,
          body: backupFile.slice(offset, offset + CHUNK),
          headers: { 'X-Setup-Code': code, 'X-Upload-Offset': String(offset), 'Content-Type': 'application/octet-stream' },
        })
        offset = res.received
      } catch (err) {
        const at = err instanceof ApiError && err.status === 409 && err.headers?.get('X-Upload-Offset')
        if (!at) throw err
        offset = Number(at)
      }
    }
    progress = 'Prüfe und entpacke das Backup …'
    const res = await post('/restore/apply', { setupCode: code, passphrase: f.passphrase })
    if (res.restart) {
      progress = 'Backup ist eingespielt. Starte den Server jetzt neu.'
      return false
    }
    progress = 'Server startet mit dem Backup neu …'
    // The server restarts in place; wait until it answers as the old one.
    for (let i = 0; i < 120; i++) {
      await new Promise((r) => setTimeout(r, 1000))
      try {
        const st = await api('/state')
        if (!st.needsSetup) break
      } catch {}
    }
    progress = ''
    return true
  }

  // In the Android app the fingerprint can fill in a stored login or passphrase.
  let stored = $state({ login: false, passphrase: false })
  $effect(() => {
    if (!isApp) return
    const off = onMessage((m) => {
      if (m.type === 'stored') stored = m
    })
    send({ type: 'hello' })
    return off
  })
  const bio = $derived((step === 'login' && stored.login) || (step === 'unlock' && stored.passphrase))

  const step = $derived.by(() => {
    if (app.needsSetup) return 'setup'
    if (!app.loggedIn) return 'login'
    if (app.locked) return 'unlock'
    return app.telegram?.step ?? 'connecting'
  })

  async function submit(e) {
    e.preventDefault()
    error = ''
    busy = true
    try {
      if (step === 'setup' && restoring) {
        if (!(await restoreBackup())) return
      } else if (step === 'setup') {
        if (f.passphrase !== f.passphrase2) throw new Error('Die Passphrasen stimmen nicht überein')
        await post('/setup', { setupCode: f.setupCode.trim(), username: f.username, password: f.password, passphrase: f.passphrase })
      } else if (step === 'login') {
        await post('/login', { username: f.username, password: f.password, code: f.code.trim() })
      } else if (step === 'unlock') {
        await post('/unlock', { passphrase: f.passphrase, force })
      } else if (step === 'phone') {
        await post('/telegram/phone', { phone: f.phone })
      } else if (step === 'code') {
        await post('/telegram/code', { code: f.tgCode })
      } else if (step === 'password') {
        await post('/telegram/password', { password: f.tgPassword })
      }
      f.password = f.passphrase = f.passphrase2 = f.tgPassword = ''
      await onchange()
    } catch (err) {
      error = err.message
      progress = ''
    } finally {
      busy = false
    }
  }

  const titles = {
    setup: ['Einrichtung', 'Lege dein Konto und die Passphrase für die Verschlüsselung an.'],
    login: ['Anmelden', 'Telegram Explorer'],
    unlock: ['Tresor entsperren', 'Nach einem Neustart oder nach dem Sperren wird die Passphrase benötigt.'],
    phone: ['Mit Telegram verbinden', 'Telefonnummer mit Ländervorwahl, zum Beispiel +49 170 1234567.'],
    code: ['Code eingeben', 'Telegram hat dir einen Code geschickt.'],
    password: ['Zweistufige Bestätigung', 'Dein Telegram-Passwort, nicht das dieser Anwendung.'],
    connecting: ['Verbinde mit Telegram', ''],
  }
</script>

<main class="gate">
  <form onsubmit={submit}>
    <h1>{titles[step][0]}</h1>
    <p>{titles[step][1]}</p>

    {#if step === 'setup'}
      <div class="modes" role="tablist">
        <button type="button" role="tab" class:active={!restoring} aria-selected={!restoring} onclick={() => (restoring = false)}>Neu einrichten</button>
        <button type="button" role="tab" class:active={restoring} aria-selected={restoring} onclick={() => (restoring = true)}>Aus Backup wiederherstellen</button>
      </div>
      <label>Einrichtungscode <small>(steht im Container-Log)</small><input bind:value={f.setupCode} required autocomplete="off" /></label>
    {/if}
    {#if step === 'setup' && restoring}
      <label>Komplett-Backup <small>(.telexfull vom alten Server)</small><input type="file" accept=".telexfull" required onchange={(e) => (backupFile = e.currentTarget.files[0] ?? null)} /></label>
      <label>Passphrase des alten Servers<input type="password" bind:value={f.passphrase} required autocomplete="off" /></label>
      <p class="hint">Danach meldest du dich mit Benutzername und Kennwort des alten Servers an. Die Telegram-Anmeldung zieht mit um.</p>
      {#if progress}<p class="wait" aria-live="polite">{progress}</p>{/if}
    {:else if step === 'setup'}
      <label>Benutzername<input bind:value={f.username} required autocomplete="username" /></label>
      <label>Kennwort<input type="password" bind:value={f.password} required minlength="8" autocomplete="new-password" /></label>
      <label>Passphrase für die Verschlüsselung<input type="password" bind:value={f.passphrase} required minlength="10" autocomplete="off" /></label>
      <label>Passphrase wiederholen<input type="password" bind:value={f.passphrase2} required autocomplete="off" /></label>
      <p class="warn">Ohne diese Passphrase sind verschlüsselte Dateien für immer verloren. Niemand kann sie zurücksetzen.</p>
    {:else if step === 'login'}
      <label>Benutzername<input bind:value={f.username} required autocomplete="username" /></label>
      <label>Kennwort<input type="password" bind:value={f.password} required autocomplete="current-password" /></label>
      <label>2FA-Code <small>(falls aktiviert, oder ein Wiederherstellungscode)</small><input bind:value={f.code} inputmode="numeric" autocomplete="one-time-code" /></label>
    {:else if step === 'unlock'}
      {#if app.movedAt}
        <p class="warn">Dieser Server wurde am {new Date(app.movedAt).toLocaleString('de-DE')} für einen Umzug stillgelegt. Benutze ihn nur weiter, wenn der neue Server nicht läuft, sonst teilen sich zwei Server dasselbe Telegram-Konto.</p>
        <label class="check"><input type="checkbox" bind:checked={force} /> Trotzdem hier weiter benutzen</label>
      {/if}
      <label>Passphrase<input type="password" bind:value={f.passphrase} required autocomplete="off" /></label>
    {:else if step === 'phone'}
      <label>Telefonnummer<input type="tel" bind:value={f.phone} required autocomplete="tel" /></label>
    {:else if step === 'code'}
      <label>Code<input bind:value={f.tgCode} required inputmode="numeric" autocomplete="one-time-code" /></label>
    {:else if step === 'password'}
      <label>Telegram-Passwort<input type="password" bind:value={f.tgPassword} required autocomplete="off" /></label>
    {:else}
      <p class="wait">Einen Moment bitte.{app.telegram?.error ? ` Letzter Fehler: ${app.telegram.error}` : ''}</p>
    {/if}

    {#if error}<p class="err" role="alert">{error}</p>{/if}
    {#if step !== 'connecting'}
      <button class="primary" disabled={busy}>{busy ? 'Bitte warten' : step === 'setup' ? (restoring ? 'Wiederherstellen' : 'Einrichten') : 'Weiter'}</button>
    {/if}
    {#if bio}
      <button type="button" class="secondary bio" onclick={() => send({ type: 'bio', step })}>Mit Fingerabdruck</button>
    {/if}
  </form>
</main>

<style>
  .gate {
    min-height: 100vh;
    display: grid;
    place-items: center;
    padding: 16px;
  }
  form {
    width: min(380px, 100%);
    background: var(--surface);
    border: 1px solid var(--line);
    border-radius: 8px;
    padding: 28px;
    box-shadow: var(--shadow-lg);
  }
  h1 {
    margin: 0 0 4px;
    font-size: 20px;
    font-weight: 600;
  }
  p {
    margin: 0 0 18px;
    color: var(--muted);
  }
  label {
    display: block;
    margin-bottom: 12px;
    font-weight: 500;
  }
  small {
    color: var(--muted);
    font-weight: 400;
  }
  input {
    margin-top: 4px;
    width: 100%;
  }
  .primary,
  .bio {
    width: 100%;
    height: 34px;
  }
  .bio {
    margin-top: 8px;
  }
  @media (pointer: coarse) {
    .primary,
    .bio {
      height: 48px;
    }
    form {
      padding: 24px 20px;
    }
  }
  .warn {
    color: var(--warning-text);
  }
  .modes {
    display: flex;
    gap: 4px;
    margin-bottom: 16px;
    padding: 3px;
    background: var(--surface-2);
    border-radius: 6px;
  }
  .modes button {
    flex: 1;
    height: 30px;
    border: 0;
    border-radius: 4px;
    background: transparent;
    color: var(--muted);
    cursor: pointer;
  }
  .modes button.active {
    background: var(--surface);
    color: var(--text);
    box-shadow: var(--shadow, 0 1px 2px rgb(0 0 0 / 0.1));
  }
  label.check {
    display: flex;
    align-items: center;
    gap: 8px;
    font-weight: 400;
  }
  label.check input {
    width: auto;
    margin: 0;
  }
  .hint {
    font-size: 13px;
  }
  .err {
    color: var(--danger);
  }
</style>
