package supervisor

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/restore"
	"github.com/BunnyWay/magic-postgres/internal/server"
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
			if wrong, err := s.attach(mounts, root, size); err != nil || wrong != nil {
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

// TestVolumeElsewhere follows the start with a volume outside the database
// folder. The server has no programs, so each start that is not refused ends
// before it writes.
func TestVolumeElsewhere(t *testing.T) {
	const none, volume = 2000 << 30, 1 << 30
	line := func(mount string) string { return "66 48 0:64 / " + mount + " rw - 9p none rw,trans=fd\n" }
	// OUT is the folder of the volume.
	const (
		is  = "The volume is at OUT. The database does not use it."
		can = "The folder OUT can be a volume. The database does not use it."
	)
	app := []string{appID}
	for name, c := range map[string]struct {
		root, other int64
		environ     []string
		// files are on the volume. A name with "/" at its end is a folder.
		files   []string
		exists  bool
		refused bool
		warning string
	}{
		"empty":             {none, volume, app, nil, false, true, is},
		"lost+found":        {none, volume, app, []string{"lost+found/"}, false, true, is},
		"database":          {none, volume, app, []string{"lost+found/", "19/docker/PG_VERSION"}, false, true, is},
		"database at top":   {none, volume, app, []string{"PG_VERSION", "base/"}, false, true, is},
		"database below":    {none, volume, app, []string{"data/PG_VERSION"}, false, true, is},
		"other version":     {none, volume, app, []string{"18/docker/PG_VERSION"}, false, true, is},
		"database, PGDATA":  {none, volume, append([]string{"PGDATA=" + root + "/a/b/c"}, app...), []string{"a/b/c/PG_VERSION"}, false, true, is},
		"other files":       {none, volume, app, []string{"lost+found/", "conf/site.conf"}, false, false, can},
		"other folder":      {none, volume, app, []string{"conf/"}, false, false, can},
		"size not clear":    {none, 0, app, nil, false, false, can},
		"not platform":      {none, volume, nil, nil, false, false, can},
		"existing database": {none, volume, app, nil, true, false, is},
		"two volumes":       {volume, volume, app, nil, false, false, ""},
		"root not clear":    {500 << 30, volume, app, nil, false, false, can},
		// The purpose of a volume does not come from a setting.
		"setting": {none, volume, append([]string{"POSTGRES_CONFIG=include_dir 'OUT'"}, app...), nil, false, true, is},
	} {
		t.Run(name, func(t *testing.T) {
			root, outside := t.TempDir(), t.TempDir()
			write := func(path, content string) {
				t.Helper()
				err := os.MkdirAll(filepath.Dir(path), 0o700)
				if !strings.HasSuffix(path, "/") {
					err = errors.Join(err, os.WriteFile(path, []byte(content), 0o600))
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			for _, file := range c.files {
				write(outside+"/"+file, "19")
			}
			named := func(text string) string { return strings.ReplaceAll(text, "OUT", outside) }
			environ := []string{folder}
			for _, line := range c.environ {
				environ = append(environ, named(line))
			}
			log := new(bytes.Buffer)
			s := &supervisor{log: log, server: &server.Server{}}
			if err := s.settings(environ, nil); err != nil {
				t.Fatal(err)
			}
			s.data = strings.Replace(s.data, "/var/lib/postgresql", root, 1)
			if c.exists {
				write(s.data+"/PG_VERSION", "19")
				write(s.data+"/global/pg_control", "x")
			}
			err := s.decide(t.Context(), "19", line(root)+line(outside), root, func(mount string) (int64, error) {
				if mount == root {
					return c.root, nil
				}
				return c.other, nil
			})
			var p *problem
			if !errors.As(err, &p) || (p.message.Code == message.WrongMount.Code) != c.refused {
				t.Fatalf("the start gives %#v", err)
			}
			if c.refused && !slices.Equal(p.details, []string{named("The volume is at OUT.")}) {
				t.Errorf("details: %q", p.details)
			}
			s.warnNoVolume()
			if got := log.String(); (c.warning == "") != (got == "") || !strings.Contains(got, named(c.warning)) {
				t.Errorf("log:\n%s", got)
			}
		})
	}
}
