// Command telex runs Telegram Explorer.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	webui "telegram-explorer/web"

	"telegram-explorer/internal/auth"
	"telegram-explorer/internal/davd"
	"telegram-explorer/internal/files"
	"telegram-explorer/internal/sftpd"
	"telegram-explorer/internal/store"
	"telegram-explorer/internal/telegram"
	"telegram-explorer/internal/thumbs"
	"telegram-explorer/internal/vault"
	"telegram-explorer/internal/web"
)

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// envInt reads a number within bounds; 0 means unset, so the default applies.
func envInt(key string, lo, hi int) int {
	v := os.Getenv(key)
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		log.Printf("%s=%q wird ignoriert, erlaubt sind %d bis %d", key, v, lo, hi)
		return 0
	}
	return n
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "restore" {
		if err := restore(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	for {
		err := run()
		if errors.Is(err, errRestart) {
			log.Print("Starte neu, um das Backup zu übernehmen")
			continue
		}
		if err != nil {
			log.Fatal(err)
		}
		return
	}
}

// errRestart makes main start the server again, after a restore was unpacked.
var errRestart = errors.New("restart")

func run() error {
	dataDir := env("DATA_DIR", "/data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	if restored, err := files.ApplyRestore(dataDir); err != nil {
		return fmt.Errorf("Backup übernehmen: %w", err)
	} else if restored {
		log.Print("Komplett-Backup übernommen")
	}
	st, err := store.Open(filepath.Join(dataDir, "telex.db"))
	if err != nil {
		return err
	}
	defer st.Close()

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(sigCtx)
	defer cancel()
	var restart atomic.Bool

	var backend files.Backend
	var tgClient *telegram.Client
	engine, err := files.New(st, nil, dataDir)
	if err != nil {
		return err
	}
	switch env("STORAGE_BACKEND", "telegram") {
	case "telegram":
		appID, err := strconv.Atoi(os.Getenv("TG_APP_ID"))
		if err != nil || os.Getenv("TG_APP_HASH") == "" {
			return errors.New("TG_APP_ID und TG_APP_HASH müssen gesetzt sein")
		}
		tgClient = &telegram.Client{AppID: appID, AppHash: os.Getenv("TG_APP_HASH"), Store: st, Vault: engine.Vault,
			Conns: envInt("TG_DOWNLOAD_CONNS", 1, 16), Reads: envInt("TG_DOWNLOAD_READS", 1, 32),
			BotTokens: strings.Split(os.Getenv("TG_BOTS"), ",")}
		backend = tgClient
	case "local":
		log.Print("ACHTUNG: lokaler Testspeicher aktiv, Dateien gehen nicht zu Telegram")
		if backend, err = files.NewLocalBackend(filepath.Join(dataDir, "local-backend")); err != nil {
			return err
		}
	default:
		return errors.New("STORAGE_BACKEND muss telegram oder local sein")
	}
	engine.Backend = backend

	manager := auth.New(st)
	sftpServer := &sftpd.Server{Addr: env("SFTP_ADDR", ":2222"), Engine: engine, Auth: manager}
	davServer := &davd.Server{Addr: env("WEBDAV_ADDR", ":8443"), Hosts: os.Getenv("WEBDAV_HOSTS"),
		CertFile: os.Getenv("WEBDAV_CERT"), KeyFile: os.Getenv("WEBDAV_KEY"), Engine: engine, Auth: manager}

	var once sync.Once
	onUnlock := func() {
		once.Do(func() {
			engine.Start(ctx)
			if tgClient != nil {
				go tgClient.Run(ctx)
			}
			go func() {
				if err := sftpServer.Run(ctx); err != nil {
					log.Printf("SFTP: %v", err)
				}
			}()
			go func() {
				if err := davServer.Run(ctx); err != nil {
					log.Printf("WebDAV: %v", err)
				}
			}()
		})
	}

	server := &web.Server{Engine: engine, Auth: manager, UI: webui.FS(), OnUnlock: onUnlock, OnSFTPChange: sftpServer.Sync, WebDAV: davServer,
		// A restore only happens before setup, so nothing has started yet that
		// could outlive this run.
		OnRestart: func() { restart.Store(true); cancel() },
		// After a backup for a move the process ends; Docker brings it back
		// locked.
		OnMoved: cancel,
		TrustProxy: os.Getenv("TRUST_PROXY") == "1", SetupCode: auth.Token(9),
		Thumbs: &thumbs.Maker{Dir: filepath.Join(dataDir, "thumbs"), FFmpeg: thumbs.FindFFmpeg(), Vault: engine.Vault,
			Open: func(ctx context.Context, n *store.Node) (thumbs.Source, error) { return engine.Open(ctx, n) }}}
	if tgClient != nil {
		server.Telegram = tgClient
		server.Bots = tgClient
	}
	if user, err := manager.User(); err != nil {
		return err
	} else if user == nil {
		log.Printf("Noch nicht eingerichtet. Einrichtungscode: %s", server.SetupCode)
	}

	httpServer := &http.Server{
		Addr:              env("HTTP_ADDR", ":8080"),
		Handler:           server.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	httpServer.RegisterOnShutdown(server.CloseStreams)
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		httpServer.Shutdown(shutdown)
	}()
	log.Printf("Web lauscht auf %s", httpServer.Addr)
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	if restart.Load() {
		return errRestart
	}
	return nil
}

// restore replaces the database with a backup taken from the storage channel.
func restore(args []string) error {
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	dataDir := fs.String("data", env("DATA_DIR", "/data"), "Datenverzeichnis")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return errors.New("Aufruf: telex restore <backup.telexbk|backup.telexfull>")
	}
	target := filepath.Join(*dataDir, "telex.db")
	if _, err := os.Stat(target); err == nil {
		return fmt.Errorf("%s existiert bereits; zuerst sichern und entfernen", target)
	}
	f, err := os.Open(fs.Arg(0))
	if err != nil {
		return err
	}
	defer f.Close()
	head := make([]byte, 8)
	io.ReadFull(f, head)
	f.Seek(0, io.SeekStart)
	passphrase := os.Getenv("TELEX_PASSPHRASE")
	if passphrase == "" {
		fmt.Print("Passphrase: ")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil {
			return err
		}
		passphrase = strings.TrimRight(line, "\r\n")
	}
	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		return err
	}
	if vault.IsStreamBackup(head) {
		m, err := files.UnpackFullBackup(f, passphrase, *dataDir)
		if err != nil {
			return err
		}
		if _, err := files.ApplyRestore(*dataDir); err != nil {
			return err
		}
		fmt.Printf("Komplett-Backup vom %s wiederhergestellt: %d Dateien\n", m.Created.Local().Format("02.01.2006 15:04"), m.Files)
		return nil
	}
	backup, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	db, err := vault.OpenBackup(backup, passphrase)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(target, db, 0o600); err != nil {
		return err
	}
	fmt.Println("Wiederhergestellt:", target)
	return nil
}
