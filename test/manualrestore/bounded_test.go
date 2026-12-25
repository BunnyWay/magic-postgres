package manualrestore

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// smallBounds are the numbers of the bounded copy for a volume with 320 MB. Only the
// numbers of recover.sh change, and no line of its logic.
var smallBounds = map[string]string{
	"floor": "50000000", "needs": "150000000", "tail": "1000000", "own": "64000000", "least": "1000000",
	"most": "80000000", "volume": "300000000", "limit": "340000000", "used": "120000000",
}

func smallRecover(t *testing.T, change map[string]string) string {
	t.Helper()
	text := string(file(t, "recover.sh"))
	numbers := maps.Clone(smallBounds)
	maps.Copy(numbers, change)
	for name, value := range numbers {
		old := regexp.MustCompile(`(?m)(^| )bound_` + name + `=[0-9]+`)
		if len(old.FindAllString(text, -1)) != 1 {
			t.Fatalf("recover.sh does not have bound_%s one time", name)
		}
		text = old.ReplaceAllString(text, "${1}bound_"+name+"="+value)
	}
	return text
}

// bounded is a destination with a small volume, the real job.sh, and recover.sh.
type bounded struct {
	*destination
	s3 *s3.Server
}

func newBounded(t *testing.T, image, script, manifest string, s *s3.Server) bounded {
	t.Helper()
	d := &destination{t: t, Container: docker.Start(t, docker.Options{Image: image, Ports: []string{}, Hosts: []string{host},
		Volumes: map[string]string{docker.SmallVolume(t, image, 306): root},
		Env:     map[string]string{"POSTGRES_PASSWORD": password, "BACKUPS": "off", "SSL_CERT_FILE": caFile},
		Files: map[string][]byte{caFile: s.CA, "/drill/recover.sh": []byte(script), "/drill/job.sh": file(t, "host/job.sh"),
			"/drill/manifest": []byte(manifest)}})}
	d.ready(1)
	d.Put("/drill/key", readKey, "root")
	d.Put("/drill/passphrase", passphrase, "root")
	return bounded{d, s}
}

// run starts a program with the settings of the full run.
func (b bounded) run(env map[string]string, args ...string) (string, error) {
	all := map[string]string{"DRILL_S3_READ_KEY_FILE": "/drill/key", "DRILL_PASSPHRASE_FILE": "/drill/passphrase",
		"DRILL_FLOOR": smallBounds["floor"], "DRILL_BOUNDED": smallBounds["needs"], "DRILL_PATIENCE": "2"}
	maps.Copy(all, env)
	command := []string{"env"}
	for name, value := range all {
		if value != "" {
			command = append(command, name+"="+value)
		}
	}
	return b.ExecRoot(append(command, args...)...)
}

func (b bounded) start(env map[string]string) {
	b.t.Helper()
	ok(b.t)(b.run(env, "bash", "/drill/job.sh", "start", "latest", "300", fmt.Sprintf("%s:%d", host, b.s3.Port), zone))
}

// end waits for the end of the job, and returns its state and its output.
func (b bounded) end(limit time.Duration) (state, out string) {
	b.t.Helper()
	until(b.t, limit, "end of the job", func() bool {
		state = ok(b.t)(b.ExecRoot("bash", "/drill/job.sh", "status", "latest"))
		return state != "state=running"
	})
	out, _ = b.ExecRoot("cat", root+"/drill-jobs/latest/out")
	return state, out
}

func (b bounded) free() int {
	b.t.Helper()
	n, err := strconv.Atoi(strings.TrimSpace(ok(b.t)(b.ExecRoot("bash", "-c", "df --output=avail -B1 "+root+" | tail -n 1"))))
	if err != nil {
		b.t.Fatal(err)
	}
	return n
}

// fill leaves this number of free bytes.
func (b bounded) fill(left int) {
	b.t.Helper()
	ok(b.t)(b.ExecRoot("fallocate", "-l", strconv.Itoa(b.free()-left), root+"/filler"))
}

// stopped proves that no process writes, and that no folder looks complete.
func (b bounded) stopped() {
	b.t.Helper()
	until(b.t, 20*time.Second, "end of all processes", func() bool { return ok(b.t)(b.ExecRoot("bash", "-c", processes)) == "" })
	if got := ok(b.t)(b.ExecRoot("ls", root+"/drill")); got != "latest.partial" {
		b.t.Errorf("the folders are %q", got)
	}
	before := b.free()
	time.Sleep(2 * time.Second)
	if after := b.free(); after < before {
		b.t.Errorf("something still writes: %d and then %d free bytes", before, after)
	}
	b.nothing()
}

func TestBounded(t *testing.T) {
	docker.Need(t)
	image := docker.Build(t, "../..")
	manifest, objects := makeSource(t, image)
	small := smallRecover(t, nil)
	during := func(part string) s3.Fault {
		return s3.Fault{Delay: time.Hour, Match: func(r *http.Request) bool { return strings.Contains(r.URL.Path, part) }}
	}
	const lost = "reason=the bounded copy lost job.sh or its free space"

	t.Run("complete", func(t *testing.T) {
		b := newBounded(t, image, small, manifest, zoneOf(t, objects))
		// The usual rule still refuses this volume.
		env := map[string]string{"DRILL_BOUNDED": "", "DRILL_DIR": root + "/usual", "DRILL_SOURCE_STOPPED": "yes",
			"DRILL_S3_ENDPOINT": fmt.Sprintf("%s:%d", host, b.s3.Port), "DRILL_S3_BUCKET": zone, "DRILL_BACKUP_NAME": "drill"}
		if _, err := b.run(env, "bash", "/drill/recover.sh", "latest", "/drill/manifest"); err == nil || field(err.Error(), "reason") != "the volume is too small" {
			t.Fatalf("the usual rule: %v", err)
		}
		// This shell keeps the smallest free space.
		first := b.free()
		go b.ExecRoot("bash", "-c", `least=999999999999; while :; do read -r now < <(df --output=avail -B1 `+root+` | tail -n 1)
			if ((now < least)); then least=$now; echo "$least" >/tmp/least.new; mv /tmp/least.new /tmp/least; fi; sleep 0.02; done`)
		b.start(nil)
		state, out := b.end(2 * time.Minute)
		if !strings.Contains(state, "end=exit\ncode=0") || field(out, "result") != "pass" || field(out, "copy_rule") != "bounded" {
			t.Fatalf("%s\n%s", state, out)
		}
		number := func(text string) int {
			n, err := strconv.Atoi(strings.TrimSpace(text))
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
		peak := first - number(ok(t)(b.ExecRoot("cat", "/tmp/least")))
		size, changes := number(field(out, "backup_bytes")), number(field(out, "change_bytes"))
		t.Logf("the backup has %d bytes, its change files %d, and the copy needed %d at most\n%s", size, changes, peak, out)
		// A second copy needs two times the backup.
		if peak < size || peak > size+changes+size/2 {
			t.Errorf("the copy needed %d bytes for a backup of %d", peak, size)
		}
		if got := number(field(out, "copy_needs")); got < size+changes+50000000 || number(field(out, "copy_free")) < got {
			t.Errorf("the rule wants %d", got)
		}
	})

	// Each of these ends before the first byte of the copy.
	refused := func(name, script, reason string, env map[string]string, prepare string) {
		t.Run(name, func(t *testing.T) {
			b := newBounded(t, image, script, manifest, zoneOf(t, objects))
			if prepare != "" {
				ok(t)(b.ExecRoot("bash", "-c", prepare))
			}
			b.start(env)
			state, out := b.end(time.Minute)
			if !strings.Contains(state, "code=1") || field(out, "reason") != reason {
				t.Errorf("%s\n%s", state, out)
			}
			if left, _ := b.ExecRoot("bash", "-c", "ls -A "+root+"/drill/*/data"); left != "" {
				t.Errorf("the copy started: %s", left)
			}
			b.nothing()
		})
	}
	const guard = "the bounded copy needs job.sh with its floor"
	refused("real numbers", string(file(t, "recover.sh")), "the volume is not the one of the bounded copy",
		map[string]string{"DRILL_BOUNDED": "90156495456", "DRILL_FLOOR": "6000000000"}, "sed -i 's/((free >= floor))/true/' /drill/job.sh")
	refused("small floor", small, guard, map[string]string{"DRILL_FLOOR": "49999999"}, "")
	refused("other number", small, "DRILL_BOUNDED is not the known number", map[string]string{"DRILL_BOUNDED": "149999999"}, "")
	refused("other copy", small, "the bounded copy needs a volume without a drill folder", nil, "install -d -o postgres -g postgres -m 700 "+root+"/drill")
	refused("used volume", small, "the volume of the bounded copy is not empty", nil, "fallocate -l 90000000 "+root+"/other")
	refused("large backup", smallRecover(t, map[string]string{"most": "2000000"}), "the backup does not have the size of the bounded copy", nil, "")
	refused("small backup", smallRecover(t, map[string]string{"least": "79000000"}), "the backup does not have the size of the bounded copy", nil, "")
	// The known number fits, and the sum of the parts does not.
	refused("large parts", smallRecover(t, map[string]string{"tail": "250000000"}), "the volume is too small for the bounded copy", nil, "")
	// The sum of the parts fits, and the known number does not.
	refused("large bound", smallRecover(t, map[string]string{"needs": "310000000"}), "the volume is too small for the bounded copy",
		map[string]string{"DRILL_BOUNDED": "310000000"}, "")

	t.Run("without job.sh", func(t *testing.T) {
		b := newBounded(t, image, small, manifest, zoneOf(t, objects))
		env := map[string]string{"DRILL_SOURCE_STOPPED": "yes", "DRILL_S3_ENDPOINT": host, "DRILL_S3_BUCKET": zone, "DRILL_BACKUP_NAME": "drill"}
		// The last one has the name of job.sh, and no lock.
		ok(t)(b.ExecRoot("bash", "-c", `mkdir /fake; printf 'bash /drill/recover.sh latest /drill/manifest\nexit $?\n' >/fake/job.sh`))
		for want, args := range map[string][]string{
			guard:                                 {"bash", "/drill/recover.sh", "latest", "/drill/manifest"},
			"the bounded copy is only for latest": {"bash", "/drill/recover.sh", "pitr", "/drill/manifest"},
			guard + " ":                           {"setsid", "-w", "bash", "/fake/job.sh", "run", "latest", "300"},
		} {
			if _, err := b.run(env, args...); err == nil || field(err.Error(), "reason") != strings.TrimSpace(want) {
				t.Errorf("%q: %v", args, err)
			}
		}
	})

	for name, c := range map[string]struct {
		part, process string
		// left is the free space, or 0 for the end of job.sh.
		left int
		// reason is empty if job.sh can be first.
		reason string
	}{
		// More than the floor is free, but not enough for the replay.
		"transfer, low space": {"/bundle/", " restore$", 100_000_000, lost},
		"transfer, no job.sh": {"/bundle/", " restore$", 0, lost},
		"replay, low space":   {field(manifest, "wal_file"), "archive-get", 40_000_000, ""},
		"replay, no job.sh":   {field(manifest, "wal_file"), "archive-get", 0, lost},
	} {
		t.Run(name, func(t *testing.T) {
			s := zoneOf(t, objects)
			s.SetFaults(during(c.part))
			b := newBounded(t, image, small, manifest, s)
			b.start(nil)
			until(t, time.Minute, "request", func() bool { return s.Affected() > 0 })
			if seen := ok(t)(b.ExecRoot("bash", "-c", processes)); !regexp.MustCompile(`(?m)` + c.process).MatchString(seen) {
				t.Fatalf("the processes are:\n%s", seen)
			}
			begin := time.Now()
			if c.left > 0 {
				b.fill(c.left)
			} else {
				ok(t)(b.ExecRoot("pkill", "-KILL", "-f", "/drill/job.sh run latest"))
			}
			b.stopped()
			state, out := b.end(20 * time.Second)
			t.Logf("%v\n%s\n%s", time.Since(begin), state, out)
			if strings.Contains(state, "code=0") || strings.Contains(out, "result=pass") || c.reason != "" && !strings.Contains(out, c.reason) {
				t.Error("the copy did not stop for the right reason")
			}
			if c.reason == "" && !strings.Contains(state, "end=space") && !strings.Contains(out, lost) {
				t.Error("nobody saw the low space")
			}
		})
	}
}
