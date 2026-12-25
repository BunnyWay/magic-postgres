package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/restore"
)

// TestVolumeOnGVisor has the line of /proc/self/mountinfo and the two sizes from
// Magic Containers. The line is the same with a volume and without one. The lock,
// the restore, and the limits of a new database follow the answer.
func TestVolumeOnGVisor(t *testing.T) {
	const (
		approval = "app-1/shop/ABCDEFGHIJKLMNOPQRSTUVWXYZ"
		recorded = `66 48 0:64 / /var/lib/postgresql rw - 9p none rw,trans=fd,rfdno=79,wfdno=79,aname=/,dfltuid=4294967294,dfltgid=4294967294,dcache=1000,cache=remote_revalidating,disable_fifo_open,directfs
`
	)
	for name, c := range map[string]struct {
		size     int64
		attached bool
		log      string
	}{
		"no volume": {3936817758208, false, "WARNING MP206"},
		"volume":    {965046272, true, ""},
		"unclear":   {0, true, "WARNING MP223"},
	} {
		t.Run(name, func(t *testing.T) {
			s, e, _, log := lost(t, appID, "RESTORE_APPROVAL="+approval)
			root := e.Volume.Root
			s.data = e.Volume.Data
			mounts := strings.Replace(recorded, "/var/lib/postgresql", root, 1)
			size := func(string) (int64, error) { return c.size, nil }
			if wrong, err := s.attach(mounts, root, size); err != nil || wrong != "" {
				t.Fatalf("%q %v", wrong, err)
			}
			if (s.volume == root) != c.attached || (s.volume == "") == c.attached {
				t.Errorf("the volume is %q", s.volume)
			}
			s.warnNoVolume()
			if got := log.String(); !strings.Contains(got, c.log) || strings.Count(got, "WARNING") != strings.Count(c.log, "WARNING") {
				t.Errorf("log:\n%s", got)
			}

			// A second container has the same volume, but not the same temporary one.
			_, err := (&supervisor{log: log, data: s.data}).attach(mounts, root, size)
			if c.attached {
				if p := refusal(t, err); p.message != message.VolumeInUse {
					t.Errorf("the second container gets %s", p.message.Code)
				}
			} else if err != nil {
				t.Errorf("a lock without a volume: %v", err)
			}

			// The folder here is on a real disk, so only a missing volume is certain.
			if got := limits(s.volume, "", nil); !c.attached && got != nil {
				t.Errorf("limits without a volume: %v", got)
			}
			p := refusal(t, s.unapproved(t.Context(), e, restore.Request{}, message.ApprovalNeeded, nil))
			if none := strings.Contains(strings.Join(p.details, "\n"), "no volume is attached"); none == c.attached {
				t.Errorf("the refusal has: %v", p.details)
			}
			if c.attached {
				return
			}
			// An approval from a different volume does not help.
			by := &planned{s: s}
			e.Tool, e.Postgres, e.Owner = by, by, restore.Approved{Receipts: e.Receipts}
			if _, err := e.Run(t.Context(), request(s.values, ownPlace)); refusal(t, notRestored(err)).message != message.ApprovalWrong {
				t.Errorf("the restore gives %v", err)
			}
			if _, err := os.Stat(filepath.Dir(s.data)); err == nil {
				t.Error("the restore wrote a file")
			}
		})
	}
}
