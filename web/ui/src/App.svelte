<script>
  import { api } from './api.js'
  import Explorer from './Explorer.svelte'
  import Gate from './Gate.svelte'
  import { live, on, startLive, stopLive } from './live.js'

  // /?edit=ID shows only the editor, for the Android app.
  const editId = Number(new URLSearchParams(location.search).get('edit')) || 0
  let app = $state(null)

  async function refresh() {
    try {
      app = await api('/state')
    } catch {}
  }

  // Logged in, the event stream reports vault and Telegram changes; before
  // that, and when the stream does not get through, the state is polled.
  const loggedIn = $derived(!!app?.loggedIn)
  $effect(() => {
    if (!loggedIn) return
    startLive()
    const offs = [
      on('state', (s) => (app = { ...app, ...s })),
      on('logout', refresh),
      on('closed', refresh),
    ]
    return () => {
      offs.forEach((off) => off())
      stopLive()
    }
  })

  $effect(() => {
    refresh()
    const timer = setInterval(() => {
      if (!live()) refresh()
    }, 3000)
    return () => clearInterval(timer)
  })

  // A short reconnect must not throw the user out of the explorer.
  let seenReady = $state(false)
  const open = $derived(app && app.loggedIn && !app.locked)
  $effect(() => {
    if (!open) seenReady = false
    else if (app.telegram?.step === 'ready') seenReady = true
  })

  // Whoever only uses other storages can leave the login of Telegram for later.
  const SKIP = 'telex-without-telegram'
  let skipped = $state(readSkip())
  function readSkip() {
    try {
      return localStorage.getItem(SKIP) === '1'
    } catch {
      return false
    }
  }
  function skip(on) {
    skipped = on
    try {
      on ? localStorage.setItem(SKIP, '1') : localStorage.removeItem(SKIP)
    } catch {}
  }

  const ready = $derived(open && (['ready', 'off'].includes(app.telegram?.step) || skipped || (seenReady && app.telegram?.step === 'connecting')))
</script>

{#if app}
  {#if ready && editId}
    {#await import('./EditorPage.svelte') then { default: EditorPage }}<EditorPage id={editId} />{/await}
  {:else if ready}
    <Explorer {app} onlogout={refresh} onconnect={() => skip(false)} />
  {:else}
    <Gate state={app} onchange={refresh} onskip={() => skip(true)} />
  {/if}
{/if}
