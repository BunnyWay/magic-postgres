package backup

import (
	"errors"
	"syscall"
)

// Space is what decides if the image must give up changes. With a full volume,
// Postgres stops, and does not start again without help.
type Space struct {
	// Total and Free are the size of the volume. Free is what Postgres can use.
	Total, Free int64
	Queue       Queue
}

// ReadSpace looks at the volume of a folder pg_wal.
func ReadSpace(wal string, segmentSize int64) (Space, error) {
	s, err := readSize(wal)
	if err != nil {
		return Space{}, err
	}
	s.Queue, err = ReadQueue(wal, segmentSize)
	return s, err
}

// readSize is ReadSpace without the queue.
func readSize(folder string) (Space, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(folder, &stat); err != nil {
		return Space{}, err
	}
	s := Space{Total: int64(stat.Blocks) * int64(stat.Bsize), Free: int64(stat.Bavail) * int64(stat.Bsize)}
	if s.Total <= 0 || s.Free < 0 {
		return Space{}, errors.New("the size of the volume is not known")
	}
	return s, nil
}

// floor is the free space that the image protects: a tenth of the volume. A
// volume writes 10 MB/s, so 256 MB are less than 30 seconds.
func (s Space) floor() int64 { return min(max(s.Total/10, 256<<20), s.Total/4, 4<<30) }

// SlotLimitMB gives a replication slot half the protected space, in whole MB.
func (s Space) SlotLimitMB() int64 { return s.floor() / 2 >> 20 }

// Low tells if the volume is almost full, for any reason.
func (s Space) Low() bool { return s.Total > 0 && s.Free < s.floor() }

// High tells if the changes that wait are an important reason. If not, it does
// not help to give them up.
func (s Space) High() bool { return s.Low() && s.Queue.Bytes >= s.floor()/4 }

// urgent tells if there is no time for a slow upload.
func (s Space) urgent() bool { return s.Free < s.floor()/2 }

// ReleaseSlot tells when the replication slot holds enough WAL to put the volume at risk.
func (s Space) ReleaseSlot(retained int64) bool {
	return s.Low() && retained >= s.floor()/4
}
