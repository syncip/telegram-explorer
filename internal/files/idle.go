package files

import (
	"context"
	"strconv"
	"sync"
	"time"
)

const autoLockSetting = "auto_lock_minutes"

// MaxAutoLock is the longest idle time that can be set, in minutes.
const MaxAutoLock = 30 * 24 * 60

// Touch records that somebody uses the storage.
func (e *Engine) Touch() { e.lastUse.Store(time.Now().Unix()) }

// Hold counts a running download as use until release is called.
func (e *Engine) Hold() (release func()) {
	e.Touch()
	e.readers.Add(1)
	return sync.OnceFunc(func() {
		e.readers.Add(-1)
		e.Touch()
	})
}

// AutoLock returns after how many idle minutes the server locks; 0 is never.
func (e *Engine) AutoLock() int { return e.number(autoLockSetting, 0) }

// SetAutoLock changes the idle time.
func (e *Engine) SetAutoLock(minutes int) error {
	return e.Store.SetSetting(autoLockSetting, []byte(strconv.Itoa(minutes)))
}

func (e *Engine) number(key string, fallback int) int {
	raw, _ := e.Store.Setting(key)
	if n, err := strconv.Atoi(string(raw)); err == nil && n >= 0 {
		return n
	}
	return fallback
}

// idle reports whether nobody used the storage for the set time. Transfers and
// checks that still run count as use.
func (e *Engine) idle(now time.Time) bool {
	minutes := e.AutoLock()
	if minutes == 0 || now.Unix()-e.lastUse.Load() < int64(minutes)*60 {
		return false
	}
	if e.readers.Load() > 0 || e.VerifyState().Running || e.Busy != nil && e.Busy() {
		return false
	}
	jobs, err := e.Store.Jobs()
	if err != nil {
		return false
	}
	for _, n := range jobs {
		if n.State == "pending" {
			return false
		}
	}
	return true
}

func (e *Engine) idleLoop(ctx context.Context) {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if e.OnIdleLock != nil && e.idle(now) {
				e.Store.Log("info", "system", "Tresor nach %d Minuten ohne Nutzung gesperrt", e.AutoLock())
				e.OnIdleLock()
				return
			}
		}
	}
}
