package scale

import "fmt"

// Full is the opt-in for one run with 80 GB on volumes of 100 GB, the largest ones of
// the platform. The usual reserve of half the data does not fit there. So Preflight
// uses a bound for each part instead, and only the host driver can do this run: it
// proves the free bytes before the first write, and stops at FullFloor.
type Full struct {
	// LifetimeHours is how long the resources can exist, with the cleanup.
	LifetimeHours float64 `json:"lifetime_hours"`
	// SignedOff tells who accepts this lifetime and its cost, and when.
	SignedOff string `json:"signed_off"`
}

const (
	FullSize   Bytes = 80e9
	FullVolume Bytes = 100e9
	// FullHours is the largest max_hours. The 10 GB run gives about 18 hours.
	FullHours = 36
	// FullTail is how many chunks come after the backup. All their change files fit
	// on the volume of the copy, also if the replay removes none.
	FullTail = 40
	// FullWaiting is how many change files of 1 MiB can wait for S3. The image gives
	// up changes only if 1 GiB waits, so the load stops long before.
	FullWaiting = 512
	// FullFloor is the free space where the run stops. The image can give up changes
	// below 4 GiB. The longest pause of the 10 GB run was 106 seconds, and its
	// fastest phase had 11.7 MB/s. Together, this is 5.5 GB.
	FullFloor Bytes = 6e9

	// fullUsable is the part of the volume that Postgres can use. A volume with
	// 30 GB had 27.83 GB, so 92.8%: GB are decimal, and the file system keeps the rest.
	fullUsable = 0.92
	// fullGrowth is for the files next to the layout. We measured 1.006.
	fullGrowth = 1.01
	// fullWAL is the change files of a chunk, as a multiple of its size. The 10 GB run
	// had 1.5, and a run with 142 MB had 2.3.
	fullWAL = 2.3
	// ownWAL is what Postgres keeps in pg_wal without a queue.
	ownWAL Bytes = 256 << 20
)

// Room is the free space of an empty volume, and what the run can need of it.
type Room struct {
	// Free is expected, and not measured.
	Free Bytes
	// Source and Copy are the most that each side needs, with FullFloor.
	Source, Copy Bytes
	// Backup is the expected size of the database in the backup.
	Backup Bytes
}

// Room calculates the bounds for a full run.
func (s Spec) Room() Room {
	l := s.Layout()
	size := func(chunks int) Bytes { return Bytes(float64(Layout{Chunks: chunks}.Size()) * fullGrowth) }
	wal := func(chunks int) Bytes { return Bytes(float64(chunks) * chunkSize * fullWAL) }
	return Room{
		Free: Bytes(float64(min(s.SourceVolume, s.RestoreVolume)) * fullUsable),
		// A chunk writes its change files before the load looks at the queue again.
		Source: size(l.Chunks) + FullWaiting<<20 + wal(1) + ownWAL + FullFloor,
		Copy:   size(l.Chunks) + wal(FullTail) + ownWAL + FullFloor,
		Backup: size(l.Chunks - FullTail),
	}
}

// fullProblems replaces the check of the reserve in Preflight.
func (s Spec) fullProblems() (problems []string) {
	add := func(bad bool, format string, args ...any) {
		if bad {
			problems = append(problems, "full_volume: "+fmt.Sprintf(format, args...))
		}
	}
	add(s.Runtime != "magic-containers", "only for magic-containers")
	add(s.Size != FullSize, "only for a size of %v", FullSize)
	add(s.SourceVolume != FullVolume || s.RestoreVolume != FullVolume, "source_volume and restore_volume must be %v, the limit of the platform", FullVolume)
	add(!(s.MaxHours <= FullHours), "max_hours: %d at most", FullHours)
	add(!(s.Full.LifetimeHours >= s.MaxHours+cleanupHours && s.Full.LifetimeHours <= FullHours+cleanupHours),
		"lifetime_hours: use max_hours and %d hours for the cleanup, and %d at most", cleanupHours, FullHours+cleanupHours)
	add(!printable(s.Full.SignedOff), "signed_off: tell in one line who accepts the lifetime and the cost, and when")
	if len(problems) == 0 {
		r := s.Room()
		add(max(r.Source, r.Copy) > r.Free, "the run can need %v, and a volume has %v", max(r.Source, r.Copy), r.Free)
	}
	return problems
}
