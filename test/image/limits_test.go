package image

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/tuning"
	"github.com/BunnyWay/magic-postgres/test/docker"
)

const (
	configFile = Root + "/19/docker/postgresql.conf"
	// advised is the advice of Postgres when a load is fast for max_wal_size.
	advised = "checkpoints are occurring too frequently"
	// largeVolume is large enough for more change files, in MB.
	largeVolume = 5000
	// hostDisk is larger than each volume of the platform, in MB. The platform
	// shows such a disk if there is no volume.
	hostDisk = 200000

	inEffect = "select concat_ws(' ', current_setting('max_wal_size'), current_setting('min_wal_size'), current_setting('checkpoint_warning'), current_setting('wal_compression'), current_setting('checkpoint_timeout'))"
	// others are the values of the image for the last three.
	others = " 0 off 5min"
	// byInitdb are the limits that initdb selects for change files of 1 MB.
	byInitdb = "64MB 5MB"
)

// TestLimitsOfNewDatabase shows the limits for the change files, and that each
// source of the administrator wins.
func TestLimitsOfNewDatabase(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	for name, c := range map[string]struct {
		megabytes    int // no volume without it
		config       string
		args         []string
		system, want string // want is empty if the volume decides
	}{
		"large volume":    {megabytes: largeVolume},
		"small volume":    {megabytes: smallVolume, want: byInitdb + others},
		"disk of a host":  {megabytes: hostDisk, want: byInitdb + others},
		"no volume":       {want: byInitdb + others},
		"POSTGRES_CONFIG": {megabytes: largeVolume, config: "max_wal_size = 512MB\ncheckpoint_warning = 7s\nwal_compression = zstd\ncheckpoint_timeout = 15min", want: "512MB 5MB 7s zstd 15min"},
		"command":         {megabytes: largeVolume, args: []string{"postgres", "-c", "min_wal_size=48MB", "--checkpoint-warning=8s"}, want: "64MB 48MB 8s off 5min"},
		"ALTER SYSTEM":    {megabytes: largeVolume, system: "max_wal_size = '96MB'; alter system set min_wal_size = '6MB'; alter system set checkpoint_warning = '9s'", want: "96MB 6MB 9s off 5min"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := Options{Env: with(normal, "POSTGRES_CONFIG", c.config), Args: c.args}
			if c.megabytes > 0 {
				o.Volume = docker.SmallVolume(t, image, c.megabytes)
			}
			d := Start(t, o)
			if c.system != "" {
				for _, sql := range strings.Split("alter system set "+c.system, ";") {
					d.Query(sql)
				}
				d.Stop()
				d.Restart()
			}
			if c.want == "" {
				size, err := strconv.ParseInt(root(t, d, "echo $(( $(stat -f -c '%b * %S' "+Root+") ))"), 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				fresh := tuning.Fresh(size, 1<<20, nil)
				if len(fresh) != 2 {
					t.Fatalf("no limits for %d bytes", size)
				}
				c.want = fresh[0].Text() + " " + fresh[1].Text() + others
			}
			if got := d.Query(inEffect); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

// TestNoAdviceAboutLimits gives a fast load to the smallest limits. The same
// load writes the advice if the administrator asks for it.
func TestNoAdviceAboutLimits(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	for config, want := range map[string]bool{"": false, "checkpoint_warning = 30s": true} {
		t.Run("config "+config, func(t *testing.T) {
			t.Parallel()
			d := Start(t, Options{Env: with(normal, "POSTGRES_CONFIG", config)})
			for range 30 {
				d.Query("select pg_logical_emit_message(false, 'load', repeat('x', 1000000)) from generate_series(1, 10)")
			}
			if n, err := strconv.Atoi(d.Query("select num_requested::text from pg_stat_checkpointer")); err != nil || n < 2 {
				t.Fatalf("%d checkpoints, %v: the load is too small", n, err)
			}
			if got := strings.Contains(d.Logs(), advised); got != want {
				t.Errorf("advice in the log: %v, want %v", got, want)
			}
		})
	}
}

// TestLimitsStay moves a database to a volume that would give a new database
// other limits. An existing volume and a restore keep their file.
func TestLimitsStay(t *testing.T) {
	s := S3(t)
	t.Parallel()
	image, _ := build(t)
	d := Start(t, restorer(t, s, docker.SmallVolume(t, image, smallVolume), "BACKUP_INTERVAL", "5s"))
	waitFor(t, d, fullDone, 1, time.Minute)
	file := root(t, d, "sha256sum "+configFile)
	lose(t, d)
	d = Start(t, approved(t, restorer(t, s, docker.SmallVolume(t, image, largeVolume))))
	contains(t, d.Logs(), restored)
	same := func(d *Database, file, limits string) {
		t.Helper()
		if got := root(t, d, "sha256sum "+configFile); got != file {
			t.Errorf("the file changed: %s, want %s", got, file)
		}
		if got := d.Query(inEffect); got != limits+others {
			t.Errorf("got %s, want %s", got, limits+others)
		}
	}
	same(d, file, byInitdb)

	volume := docker.Volume(t)
	old := Official(t, "19-trixie", volume, nil)
	file, err := old.Exec("sha256sum", configFile)
	if err != nil {
		t.Fatal(err)
	}
	old.Stop()
	same(Start(t, Options{Volume: volume}), strings.TrimSpace(file), "1GB 80MB")
}
