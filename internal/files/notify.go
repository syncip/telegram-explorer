package files

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"telegram-explorer/internal/store"
)

const (
	notifySetting  = "notify"
	notifyAttempts = 8
	notesKept      = 20
)

// notifyDelay collects what happens at about the same time into one message.
var notifyDelay = 20 * time.Second

// Notifier is a backend that can tell the owner something.
type Notifier interface {
	Notify(ctx context.Context, text string) error
}

type notes struct {
	mu      sync.Mutex
	list    []string
	dropped int
}

// CanNotify reports whether the backend can send notifications.
func (e *Engine) CanNotify() bool {
	_, ok := e.Backend.(Notifier)
	return ok
}

// Notifying reports whether notifications are switched on.
func (e *Engine) Notifying() bool { return e.CanNotify() && e.number(notifySetting, 0) == 1 }

// SetNotify switches notifications on or off.
func (e *Engine) SetNotify(on bool) error {
	value := "0"
	if on {
		value = "1"
	}
	return e.Store.SetSetting(notifySetting, []byte(value))
}

// NotifyNow sends a message right away, to try notifications out.
func (e *Engine) NotifyNow(ctx context.Context, text string) error {
	n, ok := e.Backend.(Notifier)
	if !ok {
		return errors.New("Benachrichtigungen gibt es nur mit Telegram")
	}
	if !e.Backend.Ready() {
		return ErrNotReady
	}
	return n.Notify(ctx, text)
}

// Notify queues a message for the owner if notifications are on.
func (e *Engine) Notify(format string, args ...any) {
	if !e.Notifying() {
		return
	}
	e.notes.mu.Lock()
	defer e.notes.mu.Unlock()
	if len(e.notes.list) >= notesKept {
		e.notes.dropped++
		return
	}
	e.notes.list = append(e.notes.list, fmt.Sprintf(format, args...))
}

func (e *Engine) notifyLoop(ctx context.Context) {
	ticker := time.NewTicker(notifyDelay)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			e.sendNotes(ctx)
		}
	}
}

// sendNotes delivers what has collected. It stays queued while Telegram is away.
func (e *Engine) sendNotes(ctx context.Context) {
	if !e.Backend.Ready() {
		return
	}
	e.notes.mu.Lock()
	list, dropped := e.notes.list, e.notes.dropped
	e.notes.list, e.notes.dropped = nil, 0
	e.notes.mu.Unlock()
	if len(list) == 0 {
		return
	}
	text := "Telegram Explorer\n\n" + strings.Join(list, "\n\n")
	if dropped > 0 {
		text += fmt.Sprintf("\n\nund %d weitere Meldungen, siehe Protokoll", dropped)
	}
	if err := e.NotifyNow(ctx, text); err != nil && ctx.Err() == nil {
		e.Store.Log(store.LevelWarn, store.KindSystem, "Benachrichtigung nicht gesendet: %v", err)
	}
}
