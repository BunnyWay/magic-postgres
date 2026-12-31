package image

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/settings"
	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// guideRow is one row of the table in docs/postgres-settings.md.
type guideRow struct{ name, upstream, value, when, wins string }

// guideRows reads the table. A value is the first code in its cell.
func guideRows(t *testing.T) (rows []guideRow) {
	t.Helper()
	text, err := os.ReadFile("../../docs/postgres-settings.md")
	if err != nil {
		t.Fatal(err)
	}
	code := regexp.MustCompile("`([^`]*)`")
	for line := range strings.Lines(string(text)) {
		cells := strings.Split(strings.TrimSpace(line), " | ")
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		if len(cells) != 6 {
			t.Fatalf("the row does not have 6 cells: %s", line)
		}
		first := func(cell string) string {
			if found := code.FindStringSubmatch(cell); found != nil {
				return found[1]
			}
			if cell != "Empty" {
				t.Errorf("the cell %q has no value: %s", cell, line)
			}
			return ""
		}
		// The test sets its own values, so it compares the default separately.
		for _, setting := range settings.All {
			if setting.Name == first(cells[2]) && setting.Default != "" && !strings.HasSuffix(cells[2], "by default `"+setting.Default+"`") {
				t.Errorf("the default of %s is %s: %s", setting.Name, setting.Default, line)
			}
		}
		rows = append(rows, guideRow{first(cells[0]), first(cells[1]), first(cells[2]), cells[3], strings.TrimSuffix(cells[5], " |")})
	}
	return rows
}

// option is a setting in effect, and the value in the code of its program.
type option struct{ Now, Boot string }

func optionsOf(t *testing.T, c *docker.Container) (all map[string]option) {
	t.Helper()
	out := sql(t, c, "postgres", "select json_object_agg(name, json_build_object('now', current_setting(name), 'boot', boot_val)) from pg_settings")
	if err := json.Unmarshal([]byte(out), &all); err != nil {
		t.Fatal(err)
	}
	// Without an archive, Postgres shows this text for an empty command.
	if command := all["archive_command"]; command.Now == "(disabled)" {
		command.Now = ""
		all["archive_command"] = command
	}
	return all
}

// The conditions in the column "When".
const (
	always      = "Always"
	newOne      = "New database"
	sizedOne    = "New database, volume of 4 to 100 GB"
	otherOne    = "New database, other volume"
	withAccess  = "With access from outside"
	withBackup  = "With backups"
	withReplica = "With `REPLICA_PASSWORD`"
	inCopy      = "In a copy"
	onReplica   = "On a read-only replica"
	noReplica   = "Except on a read-only replica"
	sameLine    = "After a restore on the timeline of the backup"
	newerLine   = "After a restore on a newer timeline"
	ownBackup   = "After a restore of its own backup"
	toMoment    = "After a restore with `RESTORE_TO`"
)

// TestPostgresSettingsGuide compares docs/postgres-settings.md with the settings
// of this image and of the official one, in both directions.
func TestPostgresSettingsGuide(t *testing.T) {
	s := S3(t)
	t.Parallel()
	image, _ := build(t)
	rows := guideRows(t)
	env := with(normal, "POSTGRES_DB", "shop", "ALLOWED_IPS", "", "BACKUP_INTERVAL", "45s", "BUNNYNET_MC_APPID", "app-1")

	old := docker.Volume(t)
	official := Official(t, "19-trixie", old, map[string]string{"POSTGRES_DB": "shop"})
	upstream := optionsOf(t, official)
	official.Stop()
	// Only the official Docker image listens on all addresses.
	upstream["listen_addresses"] = option{Now: upstream["listen_addresses"].Boot}

	// applies returns the rows for some conditions. The value can be the name of a
	// variable of the image.
	applies := func(t *testing.T, env map[string]string, when []string) map[string]guideRow {
		t.Helper()
		found := map[string]guideRow{}
		for _, row := range rows {
			if !slices.Contains(when, row.when) && (row.when != noReplica || slices.Contains(when, onReplica)) {
				continue
			}
			if _, twice := found[row.name]; twice {
				t.Errorf("the page has two rows for %s", row.name)
			}
			if value, ok := env[row.value]; ok {
				row.value = value
			}
			found[row.name] = row
		}
		return found
	}

	// compare looks at a database in both directions.
	compare := func(t *testing.T, d *Database, env map[string]string, when ...string) {
		t.Helper()
		page := applies(t, env, when)
		for name, is := range optionsOf(t, d.Container) {
			normally, known := upstream[name]
			if !known {
				normally.Now = is.Boot // an extension
			}
			row, listed := page[name]
			switch changed := is.Now != normally.Now; {
			case strings.HasPrefix(name, "shared_memory_size") || name == "in_hot_standby" || name == "transaction_read_only": // calculated
			case changed && !listed:
				t.Errorf("the image changes %s from %q to %q, and the page does not have it", name, normally.Now, is.Now)
			case listed && !changed:
				t.Errorf("the page has %s, but the image does not change it", name)
			case listed && (row.value != is.Now || row.upstream != normally.Now):
				t.Errorf("%s: the page has %q and %q, want %q and %q", name, row.upstream, row.value, normally.Now, is.Now)
			}
			delete(page, name)
		}
		for name := range page {
			t.Errorf("Postgres does not have %s", name)
		}
		if strings.Contains(d.Logs(), "HINT:") {
			t.Error("the log has a hint")
		}
	}

	covered := map[string]bool{}
	t.Run("cases", func(t *testing.T) {
		for name, c := range map[string]struct {
			when []string
			o    Options
		}{
			"official volume": {[]string{always}, Options{Volume: old, Env: env}},
			// This one also has no list and no public port, so it is closed.
			"other volume":         {[]string{always, newOne, otherOne}, Options{Env: env}},
			"sized volume":         {[]string{always, newOne, sizedOne}, Options{Env: env, Volume: docker.SmallVolume(t, image, largeVolume)}},
			"list, no public port": {[]string{always, newOne, otherOne, withAccess}, Options{Env: with(env, "ALLOWED_IPS", "203.0.113.7")}},
			"public port, no list": {[]string{always, newOne, otherOne, withAccess}, Options{Env: with(env, "BUNNYNET_MC_HOSTIP", "5.5.5.5",
				"BUNNYNET_MC_PUBLIC_ENDPOINTS", firstAddress+":5432")}},
			"replication": {[]string{always, newOne, otherOne, withAccess, withReplica}, Options{
				Volume: docker.SmallVolume(t, image, 1024), Env: with(env, "ALLOWED_IPS", "203.0.113.7", "REPLICA_PASSWORD", replicaPassword)}},
			"backups and copy": {[]string{always, newOne, otherOne, withBackup}, Options{Env: env, S3: s}},
		} {
			for _, when := range c.when {
				covered[when] = true
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				if c.o.Volume == "" {
					// The disk of this computer can have the size of a real volume.
					c.o.Volume = docker.SmallVolume(t, image, smallVolume)
				}
				d := Start(t, c.o)
				compare(t, d, env, c.when...)
				if c.o.S3 == nil {
					return
				}
				waitFor(t, d, fullDone, 1, time.Minute)
				// The tool has the end of a backup only in seconds.
				time.Sleep(time.Second)
				moment := now(d)
				d.Query("create table later as select 1 as n")
				lose(t, d)

				again := Options{S3: s, Volume: docker.Volume(t), Env: with(env, "BACKUP_NAME", "copy", "RESTORE_FROM", "shop")}
				compare(t, Start(t, approved(t, again)), env, append(c.when, sameLine, inCopy)...)

				again.Volume, again.Env = docker.Volume(t), with(env, "RESTORE_TO", moment)
				shown := with(env, "RESTORE_TO", strings.NewReplacer("T", " ", "Z", "+00").Replace(moment))
				again = approved(t, again)
				// Without a new backup, the next restore starts from the one of the old timeline.
				s.SetFaults(s3.Fault{Status: http.StatusServiceUnavailable, Match: func(r *http.Request) bool {
					return r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/shop/repo/backup/")
				}})
				d = Start(t, again)
				compare(t, d, shown, append(c.when, sameLine, ownBackup, toMoment)...)
				lose(t, d)
				s.SetFaults()

				again.Volume, again.Env = docker.Volume(t), env
				compare(t, Start(t, approved(t, again)), env, append(c.when, newerLine, ownBackup)...)
			})
		}
	})
	t.Run("read-only replica", func(t *testing.T) {
		t.Parallel()
		n := newInternet(t)
		p := Start(t, Options{Volume: docker.SmallVolume(t, image, 1024), Env: n.primaryEnv("POSTGRES_DB", "shop", "BACKUP_INTERVAL", "45s")})
		n.Join(p.Container, serverHost)
		r := n.follow(p, Options{Volume: docker.Volume(t), Env: n.replicaEnv("POSTGRES_DB", "other", "POSTGRES_PASSWORD_FILE", "/not-there")})
		of := map[string]string{"primary_conninfo": r.Query("show primary_conninfo")}
		if !strings.HasPrefix(of["primary_conninfo"], "host="+n.host()+" port=5432 user="+replicaRole+" ") {
			t.Errorf("the connection is %q", of["primary_conninfo"])
		}
		compare(t, r, of, always, newOne, otherOne, withReplica, onReplica)
	})
	covered[onReplica], covered[noReplica] = true, true
	for _, when := range []string{sameLine, newerLine, inCopy, ownBackup, toMoment} {
		covered[when] = true
	}
	for _, row := range rows {
		if !covered[row.when] {
			t.Errorf("%s: no case has the condition %q", row.name, row.when)
		}
	}

	// theirs are values of the customer. TestCopy has the one for the jobs of a copy.
	theirs := map[string]string{
		"listen_addresses": "127.0.0.1", "ssl": "off", "ssl_cert_file": "/x", "ssl_key_file": "/x",
		"archive_mode": "off", "archive_command": "/bin/false", "archive_timeout": "77s",
		"config_file": "/x", "hba_file": "/x", "ident_file": "/x", "unix_socket_directories": "/tmp",
		"shared_preload_libraries": "auto_explain", "checkpoint_warning": "7s",
		"cron.database_name": "postgres", "cron.use_background_workers": "off",
		"wal_buffers": "2MB", "max_wal_size": "96MB", "min_wal_size": "48MB",
		"lc_messages": "C", "lc_monetary": "C", "lc_numeric": "C", "lc_time": "C",
	}
	// These have the upstream value, and the page says that they are fixed.
	fixed := map[string]string{"data_directory": Root + "/19/docker", "archive_library": "", "ssl_sni": "off"}
	page := applies(t, env, []string{always, newOne, otherOne, withAccess, withBackup})
	for name := range page {
		if _, ok := theirs[name]; !ok && name != "wal_segment_size" {
			t.Errorf("no value of the customer for %s", name)
		}
	}
	for _, place := range []string{"command", "POSTGRES_CONFIG"} {
		t.Run(place, func(t *testing.T) {
			t.Parallel()
			values := maps.Clone(theirs)
			maps.Copy(values, map[string]string{"data_directory": "/x", "archive_library": "x", "ssl_sni": "on"})
			o := Options{S3: s, Volume: docker.Volume(t), Env: with(env, "ALLOWED_IPS", "203.0.113.7", "BACKUP_NAME", strings.ToLower(place[:7]))}
			if place == "command" {
				o.Args = []string{"postgres"}
				for name, value := range values {
					o.Args = append(o.Args, "-c", name+"="+value)
				}
			} else {
				// Postgres refuses this one in a file.
				delete(values, "config_file")
				var lines strings.Builder
				for name, value := range values {
					lines.WriteString(name + " = '" + value + "'\n")
				}
				o.Env["POSTGRES_CONFIG"] = lines.String()
			}
			got := optionsOf(t, Start(t, o).Container)
			for name := range values {
				want, listed := fixed[name]
				if !listed {
					want = page[name].value
				}
				switch page[name].wins {
				case "Yes":
					want = theirs[name]
				case "Added to yours":
					want = theirs[name] + ", " + want
				case "No", "":
				default:
					t.Errorf("%s: unknown answer %q", name, page[name].wins)
				}
				if got[name].Now != want {
					t.Errorf("%s is %q, want %q", name, got[name].Now, want)
				}
			}
		})
	}
}

// TestPostgresSettingsOrder shows which value wins, as the guide says.
func TestPostgresSettingsOrder(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	d := Start(t, Options{Volume: docker.Volume(t), Args: []string{"postgres", "-c", "work_mem=9MB"},
		Env: with(normal, "ALLOWED_IPS", "", "POSTGRES_CONFIG", "temp_buffers = 5MB\nmaintenance_work_mem = 5MB\nssl_cert_file = 'mine.crt'")})
	root(t, d, "printf 'checkpoint_warning = 6s\\ntemp_buffers = 6MB\\n' >> "+configFile)
	d.Query("alter system set maintenance_work_mem = '7MB'")
	d.Query("alter system set work_mem = '7MB'")
	d.Stop()
	d.Restart()
	for name, want := range map[string]string{
		"checkpoint_warning":   "6s",       // the file on the volume, and not the image
		"temp_buffers":         "5MB",      // POSTGRES_CONFIG, and not the file
		"maintenance_work_mem": "7MB",      // ALTER SYSTEM, and not POSTGRES_CONFIG
		"work_mem":             "9MB",      // the command, and not ALTER SYSTEM
		"ssl_cert_file":        "mine.crt", // without TLS of the image
	} {
		if got := d.Query("show " + name); got != want {
			t.Errorf("%s is %s, want %s", name, got, want)
		}
	}
}
