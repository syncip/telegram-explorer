package files

import (
	"encoding/json"
	"time"
)

const (
	backupsRecent = 5
	backupDays    = 7
	backupWeeks   = 5
)

// backupRef is a metadata backup in the storage channel.
type backupRef struct {
	ID int   `json:"id"`
	At int64 `json:"at"`
}

// parseBackups also reads the plain list of ids older versions stored.
func parseBackups(raw []byte) []backupRef {
	var refs []backupRef
	if json.Unmarshal(raw, &refs) == nil {
		return refs
	}
	var ids []int
	json.Unmarshal(raw, &ids)
	refs = nil
	for _, id := range ids {
		refs = append(refs, backupRef{ID: id})
	}
	return refs
}

// rotate decides which backups stay: the latest ones, the last of each day for
// a week and the last of each week for about a month. A mistake noticed late can
// then still be undone. refs are ordered from old to new.
func rotate(refs []backupRef, now time.Time) (kept, dropped []backupRef) {
	days, weeks := map[string]bool{}, map[[2]int]bool{}
	keep := make([]bool, len(refs))
	for i := len(refs) - 1; i >= 0; i-- {
		at := time.Unix(refs[i].At, 0).UTC()
		day := at.Format(time.DateOnly)
		year, week := at.ISOWeek()
		w := [2]int{year, week}
		age := now.Sub(at)
		keep[i] = i >= len(refs)-backupsRecent ||
			age < backupDays*24*time.Hour && !days[day] ||
			age < backupWeeks*7*24*time.Hour && !weeks[w]
		if keep[i] {
			days[day], weeks[w] = true, true
		}
	}
	for i, r := range refs {
		if keep[i] {
			kept = append(kept, r)
		} else {
			dropped = append(dropped, r)
		}
	}
	return kept, dropped
}
