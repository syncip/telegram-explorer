package files

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"telegram-explorer/internal/store"
)

const (
	autoVerifySetting = "auto_verify_days"
	autoVerifyAt      = "auto_verify_at"
	// DefaultAutoVerify is how often everything is checked, in days.
	DefaultAutoVerify = 7
	sweepFiles        = 100
)

// sweepPause keeps the check from using up what Telegram allows an account.
var sweepPause = 2 * time.Second

// AutoVerify returns every how many days all files are checked; 0 is never.
func (e *Engine) AutoVerify() int { return e.number(autoVerifySetting, DefaultAutoVerify) }

// SetAutoVerify changes how often all files are checked.
func (e *Engine) SetAutoVerify(days int) error {
	return e.Store.SetSetting(autoVerifySetting, []byte(strconv.Itoa(days)))
}

// AutoVerifyAt returns when the last such check finished, or 0.
func (e *Engine) AutoVerifyAt() int64 { return int64(e.number(autoVerifyAt, 0)) }

// autoVerify starts the regular check when it is due.
func (e *Engine) autoVerify(ctx context.Context) {
	days := e.AutoVerify()
	if days == 0 || !e.Backend.Ready() || time.Since(time.Unix(e.AutoVerifyAt(), 0)) < time.Duration(days)*24*time.Hour {
		return
	}
	if !e.sweeping.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer e.sweeping.Store(false)
		if err := e.sweep(ctx); err != nil && ctx.Err() == nil {
			e.Store.Log(store.LevelWarn, store.KindVerify, "Regelmäßige Prüfung abgebrochen: %v", err)
		}
	}()
}

// sweep asks the backend about every stored file, many at a time, and marks the
// ones that are missing. Files that are fine keep the result of better checks.
func (e *Engine) sweep(ctx context.Context) error {
	bad := map[int64]error{}
	files, blocks, found := 0, 0, 0
	for after := int64(0); ; {
		list, err := e.Store.StoredBlocks(after, sweepFiles)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			break
		}
		ids := make([]int, len(list))
		for i, b := range list {
			ids[i] = b.MsgID
		}
		sizes, err := e.Backend.Sizes(ctx, ids)
		if err != nil {
			return err
		}
		for _, b := range list {
			if b.NodeID != after {
				after = b.NodeID
				files++
			}
			blocks++
			size, ok := sizes[b.MsgID]
			switch {
			case !ok:
				bad[b.NodeID] = fmt.Errorf("Nachricht %d: %w", b.MsgID, ErrMissing)
			case size != b.Size:
				found++
				bad[b.NodeID] = fmt.Errorf("%w: Nachricht %d hat %d statt %d Bytes", ErrCorrupt, b.MsgID, size, b.Size)
			default:
				found++
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(sweepPause):
		}
	}
	if blocks > 0 && found == 0 {
		// More likely the wrong account or no access than every file lost.
		e.finishSweep()
		e.Notify("Der Speicherkanal bei Telegram ist leer oder nicht lesbar. Bitte prüfen.")
		return errors.New("keine einzige Nachricht gefunden, der Speicherkanal ist leer oder nicht lesbar")
	}
	names := []string{}
	for id, cause := range bad {
		n, err := e.Store.Get(id)
		if err != nil || n.TrashedAt != 0 || n.VerifyStatus == store.VerifyBad {
			continue // gone in the meantime, or already known
		}
		e.record(ctx, n, store.VerifyPresent, "", cause)
		names = append(names, "„"+n.Name+"“")
	}
	e.finishSweep()
	e.Store.Log(store.LevelInfo, store.KindVerify, "Regelmäßige Prüfung: %d Dateien, %d fehlen oder sind beschädigt", files, len(bad))
	if len(names) > 0 {
		shown := names[:min(len(names), 5)]
		text := fmt.Sprintf("Bei Telegram fehlen %d Datei(en) oder sind beschädigt: %s", len(names), strings.Join(shown, ", "))
		if len(names) > len(shown) {
			text += " und weitere"
		}
		e.Notify("%s", text)
	}
	return nil
}

func (e *Engine) finishSweep() {
	e.Store.SetSetting(autoVerifyAt, []byte(strconv.FormatInt(time.Now().Unix(), 10)))
}
