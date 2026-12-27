# Telegram Explorer

A self-hosted file manager with a Windows Explorer look that uses your own Telegram account as storage, and shows your SFTP, FTP and WebDAV servers next to it. Upload large files, sort them into folders, share them by link and reach them over SFTP. Files can be encrypted so that Telegram only ever sees random data.

![Telegram Explorer showing folders and files](docs/images/explorer.png)

> **Telegram is not a backup.** If your account is banned or the storage channel is deleted, your files are gone. Keep a second copy of anything important.

> **Language:** the user interface is currently available in German only.

## Contents

- [Features](#features)
- [Screenshots](#screenshots)
- [Quick start](#quick-start)
- [Configuration](#configuration)
- [Reverse proxy](#reverse-proxy)
- [Using it](#using-it)
- [More storages](#more-storages)
- [Bot protection for shares](#bot-protection-for-shares)
- [Text editor](#text-editor)
- [SFTP](#sftp)
- [WebDAV](#webdav)
- [Download helpers](#download-helpers)
- [Android app](#android-app)
- [Encryption](#encryption)
- [How files are stored](#how-files-are-stored)
- [Operations](#operations)
  - [Moving to another server](#moving-to-another-server)
- [Limitations](#limitations)
- [Development](#development)

## Features

- **Explorer interface:** folder tree, list and grid view, drag and drop, cut and paste, context menus, search, preview, light and dark mode (following the system or chosen by hand), and a layout that works on phones.
- **Previews and live updates:** photos and videos show a small preview in the list and the grid (made on the server with ffmpeg, encrypted like the file itself), and changes from another browser, the Android app, SFTP or WebDAV appear right away without reloading.
- **Android app:** a native app with fingerprint lock, background uploads, sharing from other apps and downloads, see [Android app](#android-app).
- **More storages:** connect your own servers over SFTP, FTP(S) or WebDAV, for example a NAS or Nextcloud. They appear in the sidebar beside Telegram, and files can be copied and moved between all of them. See [More storages](#more-storages).
- **Large files:** files of any size are split into segments. Uploads resume after an interruption and failed transfers are retried. Each file shows whether it is on its way to the server, on its way to Telegram or finished.
- **Optional encryption:** encrypted files are unreadable to Telegram. Unencrypted files stay normal documents you can download directly in Telegram.
- **Sharing:** public links with optional password, a lifetime from one minute to 100 years, a download limit and [protection against bots](#bot-protection-for-shares). Links open images, videos and PDFs directly. Shared files are marked in the list, and a share can be changed or ended at any time, including a new link.
- **Download helpers:** bots that download alongside your account, each adding about 5 MB/s. The app can create them at @BotFather itself.
- **Speed limits:** separate limits for traffic to and from Telegram. The status bar shows the current speed and switches the limit with one click.
- **SFTP and WebDAV:** browse, upload and download with any SFTP client, or mount the storage as a drive over WebDAV with HTTPS. Both stay off until you switch them on.
- **File checks:** a quick check asks Telegram whether a file still exists, without a download. A full check downloads it and compares checksums. Once a week the server runs the quick check on everything by itself.
- **Notifications:** optional reminders in your own Telegram chat about new logins, stuck uploads, failed backups and missing files.
- **Configurable columns:** date, type, size, encryption, sharing, state, file count, segment count, MD5 and SHA-256.
- **Activity log:** uploads, downloads, shares, deletions, checks, logins, warnings and errors.
- **Text editor:** notes in a live view like Obsidian's, as source, side by side or read only, with a formatting bar, outline, search and replace, pictures by paste or drop, and a comparison with older versions. Code is coloured for about every language. Several devices can type in one file at the same time.
- **Trash and older versions:** deleted files stay for 30 days. A final delete also removes them from Telegram right away. Overwritten files keep their older versions just as long, and *Eigenschaften* brings one back.
- **Automatic metadata backups:** an encrypted copy of the database is stored in your Telegram channel.
- **Moving to another server:** one encrypted file holds everything the server knows. Restored on a new server, it carries on exactly where the old one stopped, see [Moving to another server](#moving-to-another-server).
- **Account protection:** login rate limiting, optional two-factor authentication (TOTP) with recovery codes, and a vault you can lock by hand or after a time without use.
- **Small footprint:** one Go binary with an embedded web interface and SQLite. No external database is required.

## Screenshots

| | |
|---|---|
| ![Context menu with file actions](docs/images/context-menu.png) | ![Dark mode](docs/images/explorer-dark.png) |
| Context menu with file actions | Dark mode |
| ![Column selection](docs/images/columns.png) | ![List of shares](docs/images/shares.png) |
| Selectable columns | Shares with status and limits |
| ![Activity log](docs/images/log.png) | ![Settings](docs/images/settings.png) |
| Activity log | Settings |

The screenshots show made-up demo data.

## Quick start

You need Docker with Compose and a Telegram account. A free account is enough.

**1. Get your Telegram API credentials.** Sign in at [my.telegram.org](https://my.telegram.org), open *API development tools* and create an application. Note the `api_id` and `api_hash`.

**2. Download the example files.**

```bash
mkdir telegram-explorer && cd telegram-explorer
```

```bash
curl -O https://raw.githubusercontent.com/syncip/telegram-explorer/main/docker-compose.yml
```

```bash
curl -o .env https://raw.githubusercontent.com/syncip/telegram-explorer/main/.env.example
```

**3. Enter your credentials** in `.env`:

```ini
TG_APP_ID=1234567
TG_APP_HASH=0123456789abcdef0123456789abcdef
```

**4. Start the container and read the setup code from the log.**

```bash
docker compose up -d
```

```bash
docker compose logs telex
```

**5. Finish the setup.** Open <http://127.0.0.1:8080>, enter the setup code and choose a username, a password and an encryption passphrase. Then sign in to Telegram with your phone number. The app creates a private channel called *Telegram Explorer Storage*.

After every restart, and after locking the vault, the passphrase has to be entered once in the browser. Until then, uploads, shares and SFTP are inactive.

> **Keep your passphrase safe.** Without it, encrypted files are lost. Nobody can reset it.

### Example `docker-compose.yml`

```yaml
services:
  telex:
    image: r600/telegram-explorer:latest
    container_name: telegram-explorer
    restart: unless-stopped
    env_file: .env
    ports:
      # The web UI belongs behind an HTTPS reverse proxy, hence localhost only.
      - "127.0.0.1:8080:8080"
      # Stays closed until SFTP is switched on in the settings.
      - "2222:2222"
      # WebDAV over HTTPS, closed until WebDAV is switched on in the settings.
      - "8443:8443"
    volumes:
      - telex-data:/data
    read_only: true
    tmpfs:
      - /tmp
    cap_drop:
      - ALL
    security_opt:
      - no-new-privileges:true
    # Keeps a runaway process from taking the whole server down.
    mem_limit: 2g
    pids_limit: 512

volumes:
  telex-data:
```

### Updating

```bash
docker compose pull
```

```bash
docker compose up -d
```

Database changes are applied automatically at startup.

## Configuration

Settings are read from environment variables, usually through `.env`.

| Variable | Default | Description |
|---|---|---|
| `TG_APP_ID` | | Telegram API ID. Required with the `telegram` backend. |
| `TG_APP_HASH` | | Telegram API hash. Required with the `telegram` backend. |
| `TRUST_PROXY` | off | `1` trusts `X-Forwarded-*` headers. Use it only behind a reverse proxy. |
| `STORAGE_BACKEND` | `telegram` | `none` runs without Telegram, with connected servers only. `local` keeps files in a folder instead, for testing. |
| `DATA_DIR` | `/data` | Location of the database and temporary upload files. |
| `HTTP_ADDR` | `:8080` | Listen address of the web interface. |
| `SFTP_ADDR` | `:2222` | Listen address of the SFTP server. |
| `TG_DOWNLOAD_CONNS` | `1` | Connections per Telegram data center for downloads, 1 to 16. |
| `TG_BOTS` | | Tokens of helper bots, comma separated. See [Download helpers](#download-helpers). |
| `TG_DOWNLOAD_READS` | `4` | File parts downloaded at once, 1 to 32. While downloading, the container log shows speed and rate limits once a minute, so you can compare settings. |
| `WEBDAV_ADDR` | `:8443` | Listen address of the WebDAV server (HTTPS). |
| `WEBDAV_HOSTS` | | Names or IPs clients use for WebDAV, comma separated. The self-signed certificate is made out to them and to `localhost`. |
| `WEBDAV_CERT`, `WEBDAV_KEY` | | Paths to your own certificate and key, for example from Let's Encrypt, mounted into the container. They replace the self-signed certificate. |

Everything else is set in the web interface, including the SFTP password and keys, the segment size, speed limits and two-factor authentication.

## Reverse proxy

The web port is bound to `127.0.0.1` on purpose. On a server, put an HTTPS reverse proxy in front of it and set `TRUST_PROXY=1`.

**Caddy:**

```
storage.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

**nginx** needs these additional settings in the `location` block:

```nginx
client_max_body_size 64m;
proxy_request_buffering off;
proxy_buffering off;
proxy_read_timeout 1h;
proxy_set_header Host $host;
proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
proxy_set_header X-Forwarded-Proto $scheme;
```

**Cloudflare Tunnel** works as well. The browser uploads in 8 MiB pieces, below Cloudflare's 100 MB request limit, and the server answers each piece within seconds, also the last one of a large file: checksums are computed afterwards in the background.

To run without a proxy, set `TRUST_PROXY=0` and change the port line to `8080:8080`. Passwords then travel over the network unencrypted, which is only acceptable on a trusted home network.

## Using it

- **Upload:** drag files or folders into the window, or use *Hochladen*. The lock button in the toolbar decides whether the next upload is encrypted.
- **Unfinished uploads:** they appear in their folder as a `.tmp` row with their progress. *Fortsetzen* continues after you pick the same file again, *Verwerfen* removes it. Unfinished uploads are deleted after 7 days.
- **Folder defaults:** *Eigenschaften* on a folder sets whether uploads into it are encrypted. This also applies to SFTP.
- **Columns:** open *Spalten* or right-click the column header. Drag a column edge to resize it.
- **Share:** right-click a file and choose *Teilen*. Links open images, videos, audio, PDFs and text directly, and other files start downloading. Folders and links with a download limit show a page with a download button, so that link previews in chat apps do not use up the limit. Active shares are listed under *Freigaben*, where each one can be ended and a click on its location opens the folder with the file marked.
- **Check files:** *Datei prüfen* or *Ordner prüfen* asks Telegram whether every segment still exists with the right size. *Inhalt prüfen* downloads the file and also detects changed content.
- **Older versions:** when a file is overwritten, the previous one moves to the trash. *Eigenschaften* lists these versions, to download or restore them. Share links move along to the restored version.
- **Lock the vault:** *Tresor sperren* forgets the key until the passphrase is entered again. Until then uploads, shares, SFTP and WebDAV pause. The settings can do this automatically after a time without use.
- **Notifications:** switch them on under *Einstellungen*. They arrive as reminders in *Saved Messages* and contain file names in plain text.
- **Log:** *Protokoll* can be filtered by level and category and keeps the latest 5,000 entries.

## More storages

*Einstellungen → Speicher* adds, changes and removes storages. The plus next to *Speicher* in the sidebar leads there as well.

| Kind | Notes |
|---|---|
| SFTP | Password or private key. |
| FTP | With TLS (explicit or implicit) or without. Without TLS, password and files travel in clear text. |
| WebDAV | Nextcloud, ownCloud, a NAS and others, over HTTPS or HTTP. |

- **First connection:** an SFTP host key, or a certificate the system does not trust, is shown once for you to confirm. If it changes later, the connection stops until you confirm the new one.
- **Between storages:** copy and paste or drag files from one storage to another. Dragging within a storage moves, dragging to another one copies. Hold Ctrl to copy or Shift to move. Transfers run on the server, continue without the browser and are retried after errors.
- **Shares** work for files and folders on every storage.
- **Credentials** are stored encrypted with your passphrase. Removing a storage only removes the connection, the files stay on the server.

What is different from Telegram:

- Files are stored as they are. The app does not encrypt them.
- There is no trash and there are no older versions: deleting is final, and the app says so before.
- There are no small previews, no file checks and no text editor. Opening a file shows a preview where the browser can.
- Changes made on the server by others show up when a folder is opened again or refreshed.

You can also do without Telegram: choose *Ohne Telegram weiter* when asked to connect it, or set `STORAGE_BACKEND=none`.

## Bot protection for shares

With *Schutz vor Bots* a share checks whether a person opens the link. It runs on your server and contacts no outside service. The visitor ticks a box, and usually that is all:

1. The browser solves a small computing task, which makes mass requests expensive.
2. How the box was reached and pressed separates hands from scripts and AI agents.
3. In doubt the visitor reads digits that exist only as movement. Every single frame is plain noise, so a program that looks at screenshots finds nothing in it.

A pass is good for one hour and a few downloads, for that share and that browser only.

This stops crawlers, download scripts and general AI agents. It does not stop somebody who writes a solver for exactly this page, so use a password for anything confidential. The digits cannot be read by blind visitors. Protected links do not work with `curl` and download managers, which is the point.

## Text editor

A double-click opens text files. Everything typed is saved by itself.

- **Views for notes:** *Live* shows the finished formatting and the Markdown only where the cursor is. *Quelltext*, *Geteilt* and *Lesen* are in the list at the top.
- **Shortcuts:** `Ctrl+B` bold, `Ctrl+I` italic, `Ctrl+K` link, `Ctrl+L` task, `Ctrl+E` code, `Ctrl+Alt+1` to `4` headings, `Ctrl+F` search and replace.
- **Pictures and files:** paste them or drop them into a note. They are stored in the note's folder.
- **Older versions:** the menu compares the text with an older version and restores it.

### Together with Obsidian and other sync tools

A file can be open in the editor while a sync tool reads and writes it over SFTP or WebDAV:

- Whoever reads the file gets the text as it is in the editor at that moment.
- An upload is merged with what was typed since that tool last read the file. If both changed the same words, both variants stay in the text. The editor shows a note about it, and the version before is under *Ältere Versionen*.
- Tools that upload to a temporary name and then rename it over the original work, as do partial writes and appending.
- Share links and encryption stay when a file is overwritten.
- If a file is deleted while it is open, the editor offers to create it again. Unsaved text that no longer fits a changed file is stored next to it as `name (Entwurf)`.

This protects files that are open in the editor, and for two minutes after it was closed. Otherwise the last upload wins, as on any file server, and the older version stays in the trash for 30 days. If the sync tool itself does not check for conflicts, let it sync before you go on writing on another device.

## SFTP

SFTP stays off and its port stays closed until you set a separate SFTP password or add a public SSH key in the settings. Removing both closes the port again. Every change ends running sessions. Log in with your normal username on port 2222:

```bash
sftp -P 2222 username@storage.example.com
```

Written files first land in temporary storage and are transferred to Telegram when closed. If the connection breaks before that, the incomplete file is discarded and an existing one stays as it was. An overwritten file's old version moves to the trash.

The app does not offer its files over plain FTP, because it sends passwords in clear text.

## Download helpers

Telegram answers about five file parts of 1 MB a second per login, so downloads stay around 5 MB/s even with Premium. Every helper bot is a login of its own: the app shares the parts between the account and the bots, and each bot adds about as much again. This is untested at scale and Telegram may change its limits.

There are two ways to add helpers:

- **In the web interface:** *Settings → Speicher → Download-Helfer*. *Neuen Bot anlegen* has your account ask @BotFather for a new bot, or you paste the token of a bot you made yourself. The tokens are stored encrypted with the metadata.
- **In `.env`:** `TG_BOTS=123456:ABC…,234567:DEF…`. These bots show up in the settings but are removed only in `.env`.

Either way the app makes each bot an admin of the storage channel with the least rights Telegram has, because bots only see channels they administer. Removing a bot in the web interface takes it out of the channel; the bot itself stays at @BotFather, where `/deletebot` deletes it. An account can own 20 bots.

The container log shows how many parts each login fetched once a minute while downloading.

## WebDAV

WebDAV lets Windows, macOS, Linux and many apps mount the storage as a drive. It stays off and its port stays closed until you set a WebDAV password under *Einstellungen → Zugänge*. Log in with your normal username.

WebDAV only runs over HTTPS, because it sends the password with every request. It does not work through Cloudflare Tunnel: connect to the server directly on port 8443, by IP or a name that points to the server, and put that name into `WEBDAV_HOSTS`.

Without your own certificate the server creates one for these names. Clients only accept it once you trust it:

1. Download it under *Einstellungen → Zugänge* and compare the fingerprint shown there.
2. **Windows:** open the file, *Install certificate* → *Local machine* → *Trusted Root Certification Authorities*. Then map the drive with `https://server:8443/`.
3. **macOS:** open it in Keychain Access and set it to *Always trust*. Then *Finder → Go → Connect to Server*.

The certificate lasts 800 days and is renewed automatically 30 days before it runs out or when `WEBDAV_HOSTS` changes. You have to import the new one then. It is limited to the names it was made for, so its key cannot vouch for other websites. Certificates made by version 2.1 or older lack this limit: choose *Neu erstellen* in the settings once and import the new one.

Windows limits WebDAV downloads to 50 MB by default. To raise it to the maximum of 4 GB, set `FileSizeLimitInBytes` under `HKEY_LOCAL_MACHINE\SYSTEM\CurrentControlSet\Services\WebClient\Parameters` to `4294967295` and restart the *WebClient* service.

Like SFTP, written files first land in temporary storage and are transferred to Telegram when closed, and an overwritten file's old version moves to the trash.

## Android app

`android/` holds a native Android app (Android 11 or newer) for the same server, made for moving files between phone and PC:

- **Files:** list and grid with photo and video previews, sorting, search, a breadcrumb path, pull to refresh, and a menu on every row. Swipe a row to the side to move it to the trash, with *Rückgängig* in the note that follows. Long press selects several files.
- **Viewer:** swipe through the photos and videos of a folder, zoom with two fingers or a double tap, and play videos while they stream.
- **Upload:** *Hinzufügen* picks photos, videos or any files, or takes a photo or video with the camera. *Teilen → Telegram Explorer* from any other app asks for a target folder. Uploads run in the background with a notification, survive a weak connection and continue where they stopped; a name that already exists gets a number added.
- **Download:** *Herunterladen* saves to the *Download* folder (folders and several files as a ZIP), *Öffnen mit …* opens a file in another app, and *Senden an …* hands it to any app, for example a messenger.
- **Live:** changes made on the PC appear on the phone within a second and the other way round, without reloading.
- **Shares, trash and more:** links can be created and copied with one tap, shares and the trash have their own tabs, and the full web interface stays available under *Mehr* for the settings, the log and 2FA.
- **Stays logged in:** the app has its own login that lasts 180 days after the last use and survives server restarts. Every logged-in phone and browser is listed under *Einstellungen → Sicherheit → Angemeldete Geräte* and can be logged out there.
- **App lock:** the app asks for your fingerprint when it opens and after a pause you choose (right away up to an hour). *Bildschirminhalt schützen* blocks screenshots and the preview in the recent apps list.
- **Fingerprint login:** after you log in or unlock the vault once, the app offers to keep the password and the passphrase behind your fingerprint. After a server restart one fingerprint unlocks the vault. With 2FA the app fills in the login and you type only the code. The values are encrypted with an Android Keystore key that works only after a fingerprint check and that Android deletes when fingerprints are added or removed.
- **Large text:** buttons and text follow the phone's text size, and the app settings make them larger still.

On first start the app asks for the address you open in the browser, for example `https://explorer.example.com`. Plain `http://` works for a home network or VPN; the app warns about it. A self-signed certificate must first be installed in Android as a user certificate.

Build it with JDK 17 or newer and the Android SDK:

```bash
cd android && ./gradlew assembleRelease
```

Put `storeFile`, `storePassword`, `keyAlias` and `keyPassword` into `~/.telex-signing/keystore.properties` (or point `telex.keystoreProperties` in `android/local.properties` elsewhere) first; the signed APK is then `android/app/build/outputs/apk/release/app-release.apk`. `./gradlew assembleDebug` builds an unsigned test version without a key. The app needs the server from the same version, because it uses the device login, the previews and the live events added with it.

## Encryption

| | Encrypted | Unencrypted |
|---|---|---|
| Telegram sees | Random data, a random name, the size and the time | Content and file name |
| Downloadable in Telegram | No | Yes |
| Split into segments | Above the segment size | Above twice the segment size, at the latest above 2,000 MiB |

Encrypted is the default.

**How it works:** Argon2id derives a key from your passphrase, and that key protects a master key. Every file has its own key and is encrypted in chunks with ChaCha20-Poly1305. Changed, swapped or truncated data is detected on read.

**What it does not protect against:** encryption happens on the server, not in the browser.

- Files exist in plain text in `/data/stage` until their upload to Telegram has finished.
- Open files in the live editor keep an encrypted draft in `/data`.
- File names are stored unencrypted in the database `/data/telex.db`.
- Anyone who controls the running server can read your files.

Protect the server accordingly, ideally with an encrypted disk.

## How files are stored

```mermaid
flowchart LR
    B[Browser] -->|HTTPS| T[Telegram Explorer]
    S[SFTP client] -->|SSH| T
    T --> D[("/data: database and temporary files")]
    T -->|MTProto| C["Private Telegram channel"]
```

Each file is stored as one or more documents in a private channel of your account. The database holds the folder tree and maps files to their messages.

The segment size can be set to 128, 256, 512, 1024 or 2000 MiB. The default is 1024 MiB. It applies to new uploads only, and existing files stay readable. Telegram accepts at most 2,000 MiB per document on a free account. Smaller segments mean less repeated work after an interruption, but more messages in the channel.

Split unencrypted files appear in Telegram as `name.part001`, `name.part002` and so on.

## Operations

- **Disk space:** the server needs free space for all uploads running at the same time, at least the size of the largest file. An upload that does not fit is refused, and 256 MB always stay free.
- **Metadata backups:** every 6 hours, if something changed, an encrypted copy of the database is stored in the channel as `telex-backup-*.telexbk`. The latest 5 are kept, plus one per day for a week and one per week for about a month.
- **Trash:** entries are deleted after 30 days, and then also from Telegram.
- **Regular check:** once a week the server asks Telegram whether all files are still complete. The interval can be changed or switched off in the settings.
- **Storage channel:** do not delete messages there by hand. A quick check on the folder shows whether something is missing.

### Lost password or second factor

A recovery code replaces the 2FA code once; you get ten of them when you set 2FA up. If the password is gone too, set a new one on the server. This also switches 2FA off and logs every device out. It works while the container runs and does not touch your files or the passphrase.

```bash
docker compose exec telex telex reset-login
```

### Moving to another server

A full backup holds the whole `/data` volume: the database with folders and file names, the Telegram login, accounts and signed-in devices, shares and settings, files that have not reached Telegram yet, previews and editor drafts. It is encrypted with your passphrase. The file contents themselves stay in Telegram and are not part of it.

1. On the old server, open *Settings › Storage › Full backup for a move*, tick *Shut this server down afterwards* and download the `.telexfull` file. Once the download is complete, the server stops. When Docker starts it again, it stays locked, so two servers never use the same Telegram login at once. The unlock screen offers to take it back into use if needed.
2. On the new server, start the container with the same `.env` and an empty volume.
3. Open the web interface, choose *Restore from backup*, enter the setup code from the container log, pick the file and enter the passphrase of the old server. The file is uploaded in pieces of 16 MiB, so it also passes proxies such as Cloudflare that limit the size of a request.
4. The server restarts with the backup. Sign in with your old user name and password and unlock with your passphrase. Browsers and the Android app that were signed in stay signed in, share links keep working, and pending uploads continue.
5. Point DNS, your tunnel or your reverse proxy at the new server.

Without the web interface, the same file can be restored on the command line into an empty volume:

```bash
docker compose run --rm -v "$PWD/backup.telexfull:/backup.telexfull:ro" telex restore /backup.telexfull
```

### Restoring

If `/data` is lost and there is no full backup, download the latest backup from the channel, start with an empty volume and restore it. The passphrase is requested during the restore.

```bash
docker compose run --rm -v "$PWD/backup.telexbk:/backup.telexbk:ro" telex restore /backup.telexbk
```

## Limitations

- This is a young project for personal use and has had no independent security audit.
- It is built for a single user.
- Using Telegram as file storage may conflict with Telegram's terms of service. Automated use of an account can lead to restrictions. You use this at your own risk.
- Telegram limits transfer speed. Downloads were measured at about 5 MB/s per login even with Premium, because Telegram answers about five file parts of 1 MB a second, however many connections ask. [Download helpers](#download-helpers) add logins. Uploads reach 30 MB/s and more.
- A quick check confirms existence and size. Only a full check detects changed content.

## Development

The stack is Go with [gotd/td](https://github.com/gotd/td), SQLite and [pkg/sftp](https://github.com/pkg/sftp) on the server, and Svelte 5 with Vite for the interface. You need Go and Node.js.

Build the interface:

```bash
cd web/ui && npm ci && npm run build && cd ../..
```

Run without Telegram or Docker, using local test storage:

```bash
DATA_DIR=./data STORAGE_BACKEND=local go run ./cmd/telex
```

Run the tests:

```bash
go test ./...
```

Build the image yourself:

```bash
docker build -t telegram-explorer .
```

GitHub Actions run the tests for every branch and pull request. Every push to `main` that passes them builds the image for `linux/amd64` and `linux/arm64` and publishes it to [Docker Hub](https://hub.docker.com/r/r600/telegram-explorer).
