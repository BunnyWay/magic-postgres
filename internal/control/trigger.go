package control

import "sync/atomic"

// Trigger gives requests to the one schedule of the backups. Many requests
// become one backup. The zero value is ready. It does not survive a restart.
type Trigger struct{ waiting atomic.Bool }

// Ask is for the service. It never blocks.
func (t *Trigger) Ask() Backup {
	if t.waiting.Swap(true) {
		return BackupWaiting
	}
	return BackupAccepted
}

// Waiting tells if there is a request, and leaves it there.
func (t *Trigger) Waiting() bool { return t.waiting.Load() }

// Take is for the schedule, just before it starts the backup. A request that
// comes later gets its own backup.
func (t *Trigger) Take() bool { return t.waiting.Swap(false) }
