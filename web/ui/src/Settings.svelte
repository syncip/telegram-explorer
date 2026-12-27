<script module>
  // What the server answered last shows at once, while it is asked again.
  let known = null
</script>

<script>
  import { untrack } from 'svelte'
  import { api, copyText, formatSize, post } from './api.js'
  import Dialog from './Dialog.svelte'
  import Icon from './Icon.svelte'
  import StorageSettings from './StorageSettings.svelte'
  import { getTheme, setTheme } from './theme.js'

  // tab and start open a certain place right away, start is for the storages.
  let { app, tab: first = 'general', start, onclose, onconnect, onopen } = $props()

  let info = $state(known)
  let content = $state()
  let current = $state('')
  let next = $state('')
  let target = $state('password')
  let message = $state('')
  let error = $state('')
  let totp = $state(null)
  let totpCode = $state('')
  let sftpCurrent = $state('')
  let sftpPassword = $state('')
  let davCurrent = $state('')
  let davPassword = $state('')
  let blockMiB = $state(1024)
  let totpCurrent = $state('')
  let theme = $state(getTheme())
  let limitUp = $state(0)
  let limitDown = $state(0)
  let tab = $state(first)
  let bots = $state([])
  let botToken = $state('')
  let botBusy = $state(false)
  let moveAway = $state(false)
  let recovery = $state([])
  let sftpKeys = $state('')
  let keysCurrent = $state('')
  let autoLock = $state(0)
  let autoVerify = $state(7)

  const THEMES = [
    ['auto', 'Wie das System'],
    ['light', 'Hell'],
    ['dark', 'Dunkel'],
  ]
  const LOCK_TIMES = [
    [0, 'Nie'],
    [15, 'Nach 15 Minuten'],
    [60, 'Nach 1 Stunde'],
    [240, 'Nach 4 Stunden'],
    [720, 'Nach 12 Stunden'],
    [1440, 'Nach 1 Tag'],
  ]
  const VERIFY_TIMES = [
    [0, 'Nie'],
    [1, 'Täglich'],
    [7, 'Wöchentlich'],
    [30, 'Monatlich'],
  ]

  // The browser saves the stream itself; with a move the server shuts down
  // once the download is complete.
  async function fullBackup() {
    if (moveAway && !confirm('Nach dem Download wird dieser Server angehalten und bleibt danach gesperrt, damit nicht zwei Server dasselbe Telegram-Konto benutzen. Weiter?')) return
    let query = ''
    if (moveAway) {
      try {
        query = '?move=' + (await api('/backup/move', { method: 'POST' })).ticket
      } catch (err) {
        error = err.message
        return
      }
    }
    location.href = '/api/backup/full' + query
    message = moveAway
      ? 'Der Download läuft. Danach hält der Server an. Starte nun den neuen Server und spiele die Datei dort bei der Einrichtung ein.'
      : 'Der Download läuft. Bewahre die Datei sicher auf.'
  }

  const step = $derived(app.telegram?.step)
  const hasTelegram = $derived(step !== 'off')
  const TABS = $derived([
    { id: 'general', label: 'Allgemein', icon: 'settings' },
    { id: 'storages', label: 'Speicher', icon: 'storage' },
    ...(hasTelegram ? [{ id: 'telegram', label: 'Telegram', icon: 'plane' }] : []),
    { id: 'security', label: 'Sicherheit', icon: 'shield' },
    // They only serve the files at Telegram.
    ...(hasTelegram ? [{ id: 'access', label: 'Zugänge', icon: 'link' }] : []),
    { id: 'backup', label: 'Backup', icon: 'backup' },
  ])

  function show(id) {
    tab = id
    message = error = ''
    content?.scrollTo(0, 0)
  }

  const BLOCK_SIZES = [128, 256, 512, 1024, 2000]

  let sessions = $state([])
  const loadSessions = async () => (sessions = await api('/sessions'))
  function ago(unix) {
    const s = Date.now() / 1000 - unix
    if (s < 120) return 'gerade eben'
    if (s < 3600) return `vor ${Math.round(s / 60)} Minuten`
    if (s < 86400 * 2) return `vor ${Math.round(s / 3600)} Stunden`
    return `am ${new Date(unix * 1000).toLocaleDateString('de-DE')}`
  }
  function revoke(se) {
    if (!confirm(`„${se.name || 'Unbekanntes Gerät'}“ abmelden? Dort muss man sich danach neu anmelden.`)) return
    run(() => api(`/sessions/${se.id}`, { method: 'DELETE' }), 'Gerät abgemeldet.')
  }
  function revokeOthers() {
    if (!confirm('Alle anderen Browser und Apps abmelden?')) return
    run(() => api('/sessions', { method: 'DELETE' }), 'Alle anderen Geräte sind abgemeldet.')
  }

  async function load() {
    loadSessions().catch(() => {})
    info = known = await api('/settings')
    fill()
    if (info.bots) bots = await api('/settings/bots')
  }

  function fill() {
    blockMiB = info.blockMiB
    sftpKeys = info.sftpKeys ?? ''
    autoLock = info.autoLock
    autoVerify = info.autoVerify
    limitUp = toMiB(info.limitUp)
    limitDown = toMiB(info.limitDown)
  }

  // Bots connect in the background, so their state is fetched again while
  // their tab is open.
  $effect(() => {
    if (tab !== 'telegram' || !info?.bots) return
    const timer = setInterval(async () => {
      try {
        bots = await api('/settings/bots')
      } catch {}
    }, 4000)
    return () => clearInterval(timer)
  })

  const BOT_STATES = { connecting: 'verbindet', ready: 'bereit', error: 'Fehler' }
  const botName = (b) => (b.username ? '@' + b.username : `Bot ${b.id}`)

  async function botAction(fn) {
    message = error = ''
    botBusy = true
    try {
      const b = await fn()
      if (!b) message = 'Bot entfernt. Bei @BotFather besteht er weiter, dort kannst du ihn mit /deletebot löschen.'
      else if (b.state === 'error') error = `${botName(b)}: ${b.error}`
      else message = b.state === 'ready' ? `${botName(b)} lädt ab jetzt mit.` : `${botName(b)} verbindet sich noch.`
      botToken = ''
    } catch (err) {
      error = err.message
    }
    botBusy = false
    try {
      bots = await api('/settings/bots')
    } catch {}
  }
  const createBot = () => botAction(() => post('/settings/bots'))
  function addBot(e) {
    e.preventDefault()
    botAction(() => post('/settings/bots', { token: botToken.trim() }))
  }
  function removeBot(b) {
    if (!confirm(`${botName(b)} aus dem Speicherkanal entfernen?`)) return
    botAction(async () => {
      await api(`/settings/bots/${b.id}`, { method: 'DELETE' })
      return null
    })
  }

  $effect(() => {
    if (info) untrack(fill)
    load().catch((err) => (error = err.message))
  })

  async function run(fn, success) {
    message = error = ''
    try {
      await fn()
      message = success
      current = next = sftpCurrent = sftpPassword = totpCurrent = davCurrent = davPassword = keysCurrent = ''
      await load()
    } catch (err) {
      error = err.message
    }
  }

  function saveCredential(e) {
    e.preventDefault()
    const body = { current, ...(target === 'passphrase' ? { passphrase: next } : { password: next }) }
    const labels = { password: 'Kennwort', passphrase: 'Passphrase' }
    run(() => post(`/settings/${target}`, body), `${labels[target]} gespeichert.`)
  }

  function saveSftp(e) {
    e.preventDefault()
    run(() => post('/settings/sftp', { current: sftpCurrent, password: sftpPassword }), 'SFTP-Kennwort gespeichert, SFTP ist aktiv.')
  }

  function saveDav(e) {
    e.preventDefault()
    run(() => post('/settings/webdav', { current: davCurrent, password: davPassword }), 'WebDAV-Kennwort gespeichert, WebDAV ist aktiv.')
  }
  const disableDav = () => run(() => post('/settings/webdav', { current: davCurrent, password: '' }), 'WebDAV ist aus, der Port ist geschlossen.')
  const davUrl = $derived(info?.webdavPort ? `https://${location.hostname}:${info.webdavPort}/` : '')

  const disableSftp = () => run(() => post('/settings/sftp', { current: sftpCurrent, password: '' }), info.sftpKeys ? 'SFTP-Kennwort entfernt. Die Anmeldung geht nur noch mit Schlüssel.' : 'SFTP ist aus, der Port ist geschlossen.')
  const MIB = 1 << 20
  const toMiB = (bytes) => Math.round((bytes / MIB) * 10) / 10
  const saveLimits = (e) => {
    e.preventDefault()
    run(() => post('/settings/limits', { up: Math.round(Number(limitUp) * MIB), down: Math.round(Number(limitDown) * MIB) }), 'Geschwindigkeit gespeichert.')
  }
  const saveBlocks = () => run(() => post('/settings/blocks', { mib: Number(blockMiB) }), 'Segmentgröße gespeichert. Sie gilt für neue Uploads.')

  function beginTotp(e) {
    e.preventDefault()
    recovery = []
    run(async () => (totp = await post('/settings/totp/begin', { current: totpCurrent })), '')
  }
  const confirmTotp = () => run(async () => {
    recovery = (await post('/settings/totp/confirm', { code: totpCode.trim() })).recovery
    totp = null
    totpCode = ''
  }, 'Zwei-Faktor-Anmeldung ist aktiv.')

  function saveKeys(e) {
    e.preventDefault()
    run(() => post('/settings/sftp/keys', { current: keysCurrent, keys: sftpKeys }), 'SSH-Schlüssel gespeichert.')
  }
  const saveAutoLock = () => run(() => post('/settings/autolock', { minutes: Number(autoLock) }), 'Automatisches Sperren gespeichert.')
  const saveAutoVerify = () => run(() => post('/settings/autoverify', { days: Number(autoVerify) }), 'Regelmäßige Prüfung gespeichert.')
  const saveNotify = (e) => {
    const box = e.currentTarget
    const on = box.checked
    // After a failure the box goes back to what the server has.
    run(() => post('/settings/notify', { on }), on ? 'Benachrichtigungen sind an.' : 'Benachrichtigungen sind aus.').then(() => (box.checked = info.notify))
  }
  const testNotify = () => run(() => post('/settings/notify/test'), 'Gesendet. Die Erinnerung kommt in etwa 30 Sekunden bei Telegram an.')
  function newCert() {
    if (!confirm('Neues Zertifikat erstellen? Alle Geräte, die WebDAV nutzen, müssen es neu importieren.')) return
    run(() => post('/settings/webdav/cert'), 'Neues Zertifikat erstellt. Lade es herunter und importiere es auf deinen Geräten.')
  }

  function disableTotp(e) {
    e.preventDefault()
    recovery = []
    run(() => post('/settings/totp/disable', { current: totpCurrent }), 'Zwei-Faktor-Anmeldung ist aus.')
  }
</script>

<Dialog title="Einstellungen" size="large" {onclose}>
  <div class="layout">
    <div class="tabs" role="tablist" aria-label="Bereiche">
      {#each TABS as t (t.id)}
        <button role="tab" aria-selected={tab === t.id} class:active={tab === t.id} onclick={() => show(t.id)}><Icon name={t.icon} /><span>{t.label}</span></button>
      {/each}
    </div>

    <div class="side">
      <div class="content" role="tabpanel" bind:this={content}>
        {#if tab === 'storages'}
          <StorageSettings {app} {start} {onopen} onconnect={() => { onclose(); onconnect() }} ontelegram={() => show('telegram')} />
        {:else if !info}
          <p>{error ? 'Die Einstellungen konnten nicht geladen werden.' : 'Wird geladen …'}</p>
        {:else if tab === 'general'}
          <section>
            <h3>Darstellung</h3>
            <div class="themes" role="radiogroup" aria-label="Darstellung">
              {#each THEMES as [value, label] (value)}
                <label class:on={theme === value}><input type="radio" name="theme" {value} bind:group={theme} onchange={() => setTheme(value)} />{label}</label>
              {/each}
            </div>
          </section>
          <section>
            <h3>Überblick</h3>
            <dl>
              {#if hasTelegram}<dt>Telegram</dt><dd>{app.telegram?.user ?? 'nicht verbunden'}</dd>{/if}
              {#if info.diskFree >= 0}<dt>Frei auf diesem Server</dt><dd>{formatSize(info.diskFree)}</dd>{/if}
              {#if hasTelegram}<dt>Letztes Backup</dt><dd>{info.backupAt ? new Date(info.backupAt).toLocaleString('de-DE') : 'Noch keines'}</dd>{/if}
              <dt>Zwei-Faktor-Anmeldung</dt><dd>{info.totpEnabled ? 'Aktiv' : 'Aus'}</dd>
              {#if hasTelegram}<dt>Zugang per SFTP</dt><dd>{info.sftpEnabled ? 'Aktiv' : 'Aus'}</dd>
              <dt>Zugang per WebDAV</dt><dd>{info.webdavEnabled ? 'Aktiv' : 'Aus'}</dd>{/if}
            </dl>
          </section>
          {#if info.canNotify && hasTelegram}
            <section>
              <h3>Benachrichtigungen</h3>
              <p>Meldet neue Anmeldungen, gesperrte Fehlversuche, hängende Uploads, fehlgeschlagene Backups und fehlende Dateien als Erinnerung in „Gespeicherte Nachrichten“ bei Telegram. Dateinamen stehen darin im Klartext.</p>
              <label class="check"><input type="checkbox" checked={info.notify} onchange={saveNotify} /> Über Telegram benachrichtigen</label>
              <button class="secondary" onclick={testNotify}>Testnachricht senden</button>
            </section>
          {/if}
        {:else if tab === 'telegram'}
          <section>
            <h3>Segmentgröße</h3>
            <p>Größere Dateien werden in Segmente geteilt, jedes ist eine Nachricht bei Telegram. Bei einem Abbruch wird nur das laufende Segment wiederholt.</p>
            <p>Die Größe gilt für neue Uploads. Unverschlüsselte Dateien bleiben bis zur doppelten Größe am Stück, höchstens bis 2000 MiB.</p>
            <label>Größe pro Segment
              <select bind:value={blockMiB} onchange={saveBlocks}>
                {#if !BLOCK_SIZES.includes(info.blockMiB)}<option value={info.blockMiB}>{info.blockMiB} MiB</option>{/if}
                {#each BLOCK_SIZES as size}<option value={size}>{size} MiB{size === 1024 ? ' (Standard)' : ''}</option>{/each}
              </select>
            </label>
          </section>

          <section>
            <h3>Geschwindigkeit</h3>
            <p>Begrenzt den Verkehr zwischen Server und Telegram, 0 heißt unbegrenzt. Schnell umstellen geht auch unten rechts in der Statusleiste.</p>
            <form onsubmit={saveLimits}>
              <div class="pair">
                <label>Upload in MB/s<input type="number" min="0" step="0.1" required bind:value={limitUp} /></label>
                <label>Download in MB/s<input type="number" min="0" step="0.1" required bind:value={limitDown} /></label>
              </div>
              <button class="secondary">Speichern</button>
            </form>
          </section>

          {#if info.bots}
            <section>
              <h3>Download-Helfer</h3>
              <p>Telegram erlaubt jeder Anmeldung etwa 5 MB/s beim Herunterladen. Jeder Bot, der Admin im Speicherkanal ist, lädt mit und bringt ungefähr so viel dazu. Die App legt Bots bei @BotFather an und trägt sie im Kanal ein.</p>
              {#if bots.length}
                <ul class="bots">
                  {#each bots as b (b.id)}
                    <li>
                      <span class="name">{botName(b)}</span>
                      <span class="state {b.state}" title={b.error ?? ''}>{BOT_STATES[b.state] ?? b.state}{b.error ? `: ${b.error}` : ''}</span>
                      {#if b.source === 'env'}
                        <span class="src">aus .env</span>
                      {:else}
                        <button class="secondary" disabled={botBusy} onclick={() => removeBot(b)}>Entfernen</button>
                      {/if}
                    </li>
                  {/each}
                </ul>
              {:else}
                <p>Noch keine Download-Helfer.</p>
              {/if}
              <div class="row">
                <button class="secondary" disabled={botBusy} onclick={createBot}>{botBusy ? 'Bitte warten …' : 'Neuen Bot anlegen'}</button>
              </div>
              <form class="token" onsubmit={addBot}>
                <label>Oder Token eines vorhandenen Bots<input bind:value={botToken} required placeholder="123456789:ABC…" autocomplete="off" spellcheck="false" /></label>
                <button class="secondary" disabled={botBusy}>Hinzufügen</button>
              </form>
            </section>
          {/if}

          <section>
            <h3>Regelmäßige Prüfung</h3>
            <p>Fragt Telegram, ob alle Dateien noch vollständig da sind, ohne sie herunterzuladen.{info.autoVerifyAt ? ` Zuletzt am ${new Date(info.autoVerifyAt * 1000).toLocaleString('de-DE')}.` : ''}</p>
            <label>Alle Dateien prüfen
              <select bind:value={autoVerify} onchange={saveAutoVerify}>
                {#if !VERIFY_TIMES.some(([d]) => d === info.autoVerify)}<option value={info.autoVerify}>Alle {info.autoVerify} Tage</option>{/if}
                {#each VERIFY_TIMES as [days, label]}<option value={days}>{label}</option>{/each}
              </select>
            </label>
          </section>

        {:else if tab === 'backup'}
          {#if hasTelegram}<section>
            <h3>Backup der Metadaten</h3>
            <p>{info.backupAt ? `Letztes Backup: ${new Date(info.backupAt).toLocaleString('de-DE')}` : 'Noch kein Backup'}. Backups liegen verschlüsselt im Speicherkanal.</p>
            <button class="secondary" onclick={() => run(() => post('/backup'), 'Backup wurde gespeichert.')}>Jetzt sichern</button>
          </section>{/if}

          <section>
            <h3>Komplett-Backup für einen Umzug</h3>
            <p>Eine Datei mit allem, was dieser Server weiß: Ordner und Dateinamen, Telegram-Anmeldung, verbundene Speicher, Konten und angemeldete Geräte, Freigaben, Einstellungen, noch nicht hochgeladene Dateien, Vorschaubilder und Editor-Entwürfe. Sie ist mit deiner Passphrase verschlüsselt.</p>
            <p>Auf einem neuen Server startest du den Container mit leerem Volume und wählst bei der Einrichtung „Aus Backup wiederherstellen“. Dort geht es genau an dieser Stelle weiter.</p>
            <label class="check"><input type="checkbox" bind:checked={moveAway} /> Diesen Server danach stilllegen (für einen Umzug)</label>
            <button class="secondary" onclick={fullBackup}>Komplett-Backup herunterladen</button>
          </section>
        {:else if tab === 'security'}
          <section>
            <h3>Angemeldete Geräte</h3>
            <p>Browser bleiben 7 Tage angemeldet, die Android-App bleibt angemeldet, solange sie mindestens alle 180 Tage genutzt wird. Ein neues Web-Kennwort meldet alle anderen ab.</p>
            <ul class="bots devices">
              {#each sessions as se (se.id)}
                <li>
                  <span class="name">{se.name || 'Unbekanntes Gerät'}</span>
                  <span class="state">{se.kind === 'app' ? 'App' : 'Browser'} · {se.current ? 'dieses Gerät' : ago(se.lastSeen)}{se.ip ? ` · ${se.ip}` : ''}</span>
                  {#if !se.current}<button class="secondary" onclick={() => revoke(se)}>Abmelden</button>{/if}
                </li>
              {/each}
            </ul>
            {#if sessions.length > 1}
              <button class="secondary" onclick={revokeOthers}>Alle anderen abmelden</button>
            {/if}
          </section>

          <section>
            <h3>Tresor automatisch sperren</h3>
            <p>Ohne Nutzung wird der Schlüssel vergessen und die Passphrase wieder benötigt. Bis dahin ruhen auch Freigaben, SFTP und WebDAV. Laufende Übertragungen werden abgewartet.</p>
            <label>Sperren
              <select bind:value={autoLock} onchange={saveAutoLock}>
                {#if !LOCK_TIMES.some(([m]) => m === info.autoLock)}<option value={info.autoLock}>Nach {info.autoLock} Minuten</option>{/if}
                {#each LOCK_TIMES as [minutes, label]}<option value={minutes}>{label}</option>{/each}
              </select>
            </label>
          </section>

          <section>
            <h3>Zugangsdaten ändern</h3>
            <form onsubmit={saveCredential}>
              <label>Was ändern?
                <select bind:value={target}>
                  <option value="password">Web-Kennwort</option>
                  <option value="passphrase">Passphrase der Verschlüsselung</option>
                </select>
              </label>
              <label>Aktuelles Web-Kennwort<input type="password" bind:value={current} required autocomplete="current-password" /></label>
              <label>Neuer Wert<input type="password" bind:value={next} required autocomplete="new-password" /></label>
              <button class="secondary">Speichern</button>
            </form>
          </section>

          <section>
            <h3>Zwei-Faktor-Anmeldung</h3>
            {#if info.totpEnabled}
              {#if recovery.length}
                <p>Bewahre diese Wiederherstellungscodes sicher auf. Jeder ersetzt einmal den Code aus der App, falls dein Handy weg ist. Sie werden nur jetzt angezeigt.</p>
                <code class="codes">{recovery.join('\n')}</code>
                <button class="secondary copy" onclick={() => copyText(recovery.join('\n'))}>Codes kopieren</button>
              {:else}
                <p>Aktiv, noch {info.recoveryLeft} Wiederherstellungscodes übrig.{info.recoveryLeft < 3 ? ' Für neue Codes schalte 2FA ab und richte es neu ein.' : ''}</p>
              {/if}
              <form onsubmit={disableTotp}>
                <label>Aktuelles Web-Kennwort<input type="password" bind:value={totpCurrent} required autocomplete="current-password" /></label>
                <button class="secondary">Abschalten</button>
              </form>
            {:else if totp}
              <p>Scanne den Code mit deiner Authenticator-App oder trage den Schlüssel von Hand ein:</p>
              {#if totp.qr}<img class="qr" src={totp.qr} alt="QR-Code für die Authenticator-App" />{/if}
              <code>{totp.secret}</code>
              <label>Code aus der App<input bind:value={totpCode} inputmode="numeric" autocomplete="one-time-code" /></label>
              <button class="secondary" onclick={confirmTotp}>Bestätigen</button>
            {:else}
              <p>Aus. Bei der Anmeldung wird nur das Kennwort abgefragt.</p>
              <form onsubmit={beginTotp}>
                <label>Aktuelles Web-Kennwort<input type="password" bind:value={totpCurrent} required autocomplete="current-password" /></label>
                <button class="secondary">Einrichten</button>
              </form>
            {/if}
          </section>
        {:else}
          <p>Damit andere Programme und Geräte auf die Dateien bei Telegram zugreifen. Eigene Server bindest du unter „Speicher“ ein.</p>
          <section class="first">
            <h3>SFTP</h3>
            <p>{info.sftpEnabled ? `Aktiv, Benutzer „${info.username}“, Port 2222.` : 'Aus, der Port ist geschlossen. Mit einem Kennwort oder einem SSH-Schlüssel wird SFTP eingeschaltet.'}</p>
            <form onsubmit={saveSftp}>
              <label>Aktuelles Web-Kennwort<input type="password" bind:value={sftpCurrent} required autocomplete="current-password" /></label>
              <label>{info.sftpPassword ? 'Neues SFTP-Kennwort' : 'SFTP-Kennwort'}<input type="password" bind:value={sftpPassword} required autocomplete="new-password" /></label>
              <div class="row">
                <button class="secondary">{info.sftpPassword ? 'Kennwort ändern' : 'Kennwort setzen'}</button>
                {#if info.sftpPassword}<button type="button" class="secondary" disabled={!sftpCurrent} onclick={disableSftp}>{info.sftpKeys ? 'Kennwort entfernen' : 'SFTP abschalten'}</button>{/if}
              </div>
            </form>
            <form class="token" onsubmit={saveKeys}>
              <label>Öffentliche SSH-Schlüssel, einer pro Zeile<textarea rows="3" bind:value={sftpKeys} placeholder="ssh-ed25519 AAAA… name" spellcheck="false" autocomplete="off"></textarea></label>
              <label>Aktuelles Web-Kennwort<input type="password" bind:value={keysCurrent} required autocomplete="current-password" /></label>
              <button class="secondary">Schlüssel speichern</button>
            </form>
          </section>

          {#if info.webdavPort}
            <section>
              <h3>WebDAV</h3>
              <p>{info.webdavEnabled ? `Aktiv, Benutzer „${info.username}“, Port ${info.webdavPort}, nur verschlüsselt (HTTPS).` : 'Aus, der Port ist geschlossen. Mit einem Kennwort wird WebDAV eingeschaltet.'}</p>
              <p>WebDAV geht nicht über den Cloudflare-Tunnel. Verbinde dich direkt mit dem Server, über seine IP oder einen Namen, der auf ihn zeigt, zum Beispiel {davUrl || 'https://server:8443/'}</p>
              {#if info.webdavCert}
                <div class="cert">
                  <p>{info.webdavCert.own ? 'Eigenes Zertifikat' : 'Selbst erstelltes Zertifikat'} für {info.webdavCert.hosts.join(', ')}, gültig bis {new Date(info.webdavCert.notAfter * 1000).toLocaleDateString('de-DE')}.{info.webdavCert.own ? '' : ' Damit Windows, macOS oder dein Programm ihm vertraut, importiere es einmal als vertrauenswürdige Stammzertifizierungsstelle.'}</p>
                  <p>Fingerabdruck (SHA-256):</p>
                  <code>{info.webdavCert.fingerprint}</code>
                  {#if !info.webdavCert.own}<a class="button secondary" href="/api/settings/webdav/cert" download>Zertifikat herunterladen</a>
                    <button class="secondary" onclick={newCert}>Neu erstellen</button>{/if}
                </div>
              {:else if info.webdavError}
                <p class="err">Zertifikat: {info.webdavError}</p>
              {/if}
              <form onsubmit={saveDav}>
                <label>Aktuelles Web-Kennwort<input type="password" bind:value={davCurrent} required autocomplete="current-password" /></label>
                <label>{info.webdavEnabled ? 'Neues WebDAV-Kennwort' : 'WebDAV-Kennwort'}<input type="password" bind:value={davPassword} required autocomplete="new-password" /></label>
                <div class="row">
                  <button class="secondary">{info.webdavEnabled ? 'Kennwort ändern' : 'WebDAV einschalten'}</button>
                  {#if info.webdavEnabled}<button type="button" class="secondary" disabled={!davCurrent} onclick={disableDav}>WebDAV abschalten</button>{/if}
                </div>
              </form>
            </section>
          {/if}
        {/if}
      </div>
      {#if message}<p class="note ok" role="status"><Icon name="check" size={16} />{message}</p>{/if}
      {#if error}<p class="note err" role="alert"><Icon name="info" size={16} />{error}</p>{/if}
    </div>
  </div>
</Dialog>

<style>
  .layout {
    display: flex;
    height: 100%;
  }
  .tabs {
    display: grid;
    gap: 4px;
    align-content: start;
    width: 190px;
    flex: none;
    padding: 14px 12px;
    border-right: 1px solid var(--line);
    background: var(--surface-2);
  }
  .tabs button {
    display: flex;
    align-items: center;
    gap: 11px;
    height: 40px;
    padding: 0 12px;
    border: 0;
    border-radius: var(--radius);
    background: none;
    text-align: left;
    cursor: pointer;
  }
  .tabs button:hover {
    background: var(--hover);
  }
  .tabs button.active {
    background: var(--accent);
    color: var(--on-accent);
    font-weight: 600;
  }
  .side {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
  }
  .content {
    flex: 1;
    min-height: 0;
    overflow: auto;
    padding: 18px 22px 22px;
  }
  section {
    padding: 20px 0;
    border-top: 1px solid var(--line);
  }
  section:is(:first-child, .first) {
    border-top: 0;
    padding-top: 0;
  }
  dl {
    display: grid;
    grid-template-columns: auto 1fr;
    gap: 9px 24px;
    margin: 0;
  }
  dt {
    color: var(--muted);
  }
  dd {
    margin: 0;
    font-weight: 500;
    overflow-wrap: anywhere;
  }
  .themes {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(140px, 1fr));
    gap: 8px;
  }
  .themes label {
    display: flex;
    align-items: center;
    gap: 10px;
    min-height: var(--control);
    margin: 0;
    padding: 0 14px;
    border: 1px solid var(--control-line);
    border-radius: var(--radius);
    cursor: pointer;
  }
  .themes label:hover {
    border-color: var(--accent);
  }
  .themes label.on {
    border-color: var(--accent);
    background: var(--accent-soft);
  }
  .cert {
    margin-bottom: 14px;
  }
  .pair {
    display: flex;
    gap: 12px;
  }
  .pair label {
    flex: 1;
    min-width: 0;
  }
  h3 {
    margin: 0 0 8px;
    font-size: 15px;
    font-weight: 650;
  }
  p {
    margin: 0 0 12px;
    max-width: 68ch;
    color: var(--muted);
    overflow-wrap: anywhere;
  }
  label {
    display: grid;
    gap: 6px;
    margin-bottom: 14px;
    font-weight: 600;
  }
  label :is(input, select, textarea) {
    font-weight: 400;
  }
  label.check {
    display: flex;
    align-items: center;
    gap: 10px;
    font-weight: 500;
    cursor: pointer;
  }
  .row {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
  }
  code {
    display: block;
    padding: 10px 12px;
    margin-bottom: 12px;
    background: var(--surface-2);
    border: 1px solid var(--line-strong);
    border-radius: var(--radius);
    overflow-wrap: anywhere;
    user-select: all;
  }
  .codes {
    white-space: pre-line;
    font-variant-numeric: tabular-nums;
  }
  .copy {
    margin-bottom: 14px;
  }
  .qr {
    display: block;
    width: 200px;
    max-width: 100%;
    margin-bottom: 12px;
    border-radius: var(--radius);
  }
  textarea {
    width: 100%;
    resize: vertical;
    font: 12px/1.5 Consolas, 'Cascadia Mono', monospace;
  }
  .bots {
    list-style: none;
    margin: 0 0 14px;
    padding: 0;
    border: 1px solid var(--line-strong);
    border-radius: var(--radius);
  }
  .bots li {
    display: flex;
    align-items: center;
    gap: 12px;
    min-height: 48px;
    padding: 5px 6px 5px 14px;
    border-top: 1px solid var(--line);
  }
  .bots li:first-child {
    border-top: 0;
  }
  .bots .name {
    font-weight: 600;
  }
  .bots .state {
    flex: 1;
    min-width: 0;
    color: var(--muted);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .bots .state.error {
    color: var(--danger);
  }
  .bots .src {
    color: var(--muted);
    font-size: 12px;
  }
  .token {
    margin-top: 18px;
  }
  p.err {
    color: var(--danger);
  }
  /* Always in view, wherever the button was that caused it. */
  .note {
    display: flex;
    align-items: center;
    gap: 10px;
    max-width: none;
    margin: 0;
    padding: 11px 22px;
    border-top: 1px solid var(--line);
    flex: none;
  }
  .note > :global(svg) {
    flex: none;
  }
  .note.ok {
    background: color-mix(in srgb, #2f9e62 12%, var(--surface));
    color: var(--success-text);
  }
  .note.err {
    background: color-mix(in srgb, var(--danger) 12%, var(--surface));
  }
  @media (max-width: 640px) {
    .layout {
      flex-direction: column;
    }
    .side {
      min-height: 0;
    }
    .tabs {
      display: flex;
      width: auto;
      padding: 8px;
      border-right: 0;
      border-bottom: 1px solid var(--line);
      overflow-x: auto;
    }
    .tabs button {
      flex: 1 0 68px;
      flex-direction: column;
      justify-content: center;
      gap: 3px;
      height: 54px;
      padding: 0 2px;
      font-size: 12.5px;
    }
    .content {
      padding: 16px;
    }
    .devices li {
      flex-wrap: wrap;
      gap: 2px 12px;
      padding: 8px 8px 8px 14px;
    }
    .devices .state {
      flex-basis: 100%;
      order: 2;
      white-space: normal;
    }
  }
</style>
