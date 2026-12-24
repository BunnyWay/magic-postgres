package image

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

const fakeTime = "/tmp/later"

// setClock is a script that moves the clock by some days. Each process in the
// container reads the file at each look at the clock, and stops if the file is
// empty. So the complete file must appear in one step.
const setClock = `echo "+$1d" > ` + fakeTime + `.new && mv -f ` + fakeTime + `.new ` + fakeTime

// calendar is a database whose clock can jump by days. Postgres and the backup
// tool see the same time.
type calendar struct {
	*Database
	t    *testing.T
	s    *s3.Server
	days int
	keep int
}

func newCalendar(t *testing.T, s *s3.Server, keep int, passphrase string) *calendar {
	t.Helper()
	base, _ := build(t)
	image := docker.BuildOn(t, base, "RUN apt-get update && apt-get install -y --no-install-recommends faketime && rm -rf /var/lib/apt/lists/* && ln -s /usr/lib/*/faketime/libfaketime.so.1 /faketime.so")
	program := filepath.Join(t.TempDir(), "clock")
	cmd := exec.Command("go", "build", "-o", program, "./clock")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	content, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	d := Start(t, Options{Image: image, Volume: docker.Volume(t), S3: s, Files: map[string][]byte{"/clock": content},
		Env: with(normal, "BACKUP_PASSPHRASE", passphrase, "BACKUP_INTERVAL", "5s", "LD_PRELOAD", "/faketime.so", "FAKETIME_TIMESTAMP_FILE", fakeTime,
			"FAKETIME_NO_CACHE", "1", "FAKETIME_DONT_FAKE_MONOTONIC", "1")})
	root(t, d, "chmod 755 /clock")
	waitFor(t, d, fullDone, 1, time.Minute)
	d.Query("create table days (day int, at timestamptz default now())")
	return &calendar{Database: d, t: t, s: s, keep: keep}
}

// to jumps to a day, and makes one step of the schedule. It returns the codes
// of the messages, and the complete text.
func (c *calendar) to(day int) (codes, text string) {
	c.t.Helper()
	c.days = day
	if out, err := c.Exec("bash", "-c", setClock, "clock", fmt.Sprint(day)); err != nil {
		c.t.Fatal(err, out)
	}
	c.Query(fmt.Sprintf("insert into days values (%d)", day))
	c.Query("select pg_switch_wal()")
	text, err := c.Exec("/clock", fmt.Sprint(day), fmt.Sprint(c.keep))
	if err != nil {
		c.t.Fatal(err, text)
	}
	c.t.Logf("day %d: %s", day, strings.ReplaceAll(text, "\n", " | "))
	if strings.Contains(text, "did not confirm") {
		o := tool(c.t, c.Database, "verify", "--output=text", "--verbose")
		c.t.Logf("the tool says:\n%s\nand:\n%s", o.Stdout, o.Stderr)
	}
	for _, line := range strings.Split(text, "\n") {
		if code, _, _ := strings.Cut(line, " "); strings.HasPrefix(code, "MP") {
			codes += " " + code
		}
	}
	return strings.TrimSpace(codes), text
}

// files are the names in S3, without the lists that change with each backup.
func (c *calendar) files() []string {
	var names []string
	for key := range c.s.Objects() {
		if !strings.Contains(key, ".info") && !strings.Contains(key, "/backup.history/") && !strings.HasSuffix(key, "/") {
			names = append(names, strings.TrimPrefix(key, place))
		}
	}
	slices.Sort(names)
	return names
}

func (c *calendar) list() string {
	o := tool(c.t, c.Database, "info", "--output=json")
	files := tool(c.t, c.Database, "repo-ls", "--recurse", "--output=json")
	r := backup.Inspect(o, "", files, backup.Want{Major: "19", SegmentSize: 1 << 20})
	var text strings.Builder
	for _, b := range r.Backups {
		fmt.Fprintf(&text, "%s %s %v\n", b.Label, b.First, b.Good())
	}
	return text.String()
}

// TestClockChangesInOneStep has a reader that opened the file before a change.
// It must still get the complete old time.
func TestClockChangesInOneStep(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	got := docker.Shell(t, image, docker.Volume(t), Root, "set -- 2; "+setClock+"; exec 3< "+fakeTime+"; set -- 4; "+setClock+"; cat <&3; cat "+fakeTime+"; ls "+fakeTime+"*")
	if want := "+2d\n+4d\n" + fakeTime; got != want {
		t.Errorf("the readers get %q, want %q", got, want)
	}
}

// TestDeletionOfOldBackups runs the schedule for some weeks, with the real
// tool. A damaged base stops the deletion, although all sizes are correct. The
// deletion then removes only what nobody needs, and the first and the last
// moment of the kept days can still be restored.
func TestDeletionOfOldBackups(t *testing.T) {
	s := S3(t)
	t.Parallel()
	c := newCalendar(t, s, 6, "")
	for _, day := range []int{2, 4, 6, 8, 10, 12, 14} {
		if codes, text := c.to(day); codes != "MP308" {
			t.Fatalf("day %d: %s", day, text)
		}
	}
	all := fulls(s)
	if len(all) != 2 {
		t.Fatalf("full backups: %v", all)
	}
	first, base := all[0], all[1]

	// The base has the correct size, but the wrong content.
	var damaged string
	for _, key := range c.files() {
		if strings.HasPrefix(key, "backup/main/"+base+"/bundle/") {
			damaged = place + key
		}
	}
	content, ok := s.Read(damaged)
	if !ok || len(content) < 100 {
		t.Fatal("the base has no data")
	}
	content = bytes.Clone(content)
	wrong := bytes.Clone(content)
	for i := len(wrong) / 2; i < len(wrong)/2+50; i++ {
		wrong[i] ^= 0xff
	}
	s.Write(damaged, wrong)

	// Without our checks, the tool deletes the last good backup.
	byTime := tool(t, c.Database, "expire", "--dry-run", "--repo1-retention-full-type=time", "--repo1-retention-full=6", "--log-level-console=info")
	contains(t, string(byTime.Stdout), "remove expired backup "+first)
	// The configuration of the image selects nothing.
	alone := tool(t, c.Database, "expire", "--dry-run", "--log-level-console=info")
	if alone.Exit != 0 || strings.Contains(string(alone.Stdout), "remove") {
		t.Errorf("the tool alone wants to delete: %s", alone.Stdout)
	}

	before := c.files()
	if codes, text := c.to(16); codes != "MP308 MP318" || !strings.Contains(text, "did not confirm the backups that stay") {
		t.Fatalf("a damaged base gives: %s", text)
	}
	for _, key := range before {
		if !slices.Contains(c.files(), key) {
			t.Fatalf("%s is gone", key)
		}
	}
	s.Write(damaged, content)

	list := c.list()
	t.Logf("before the deletion:\n%s", list)
	before = c.files()
	if codes, text := c.to(18); codes != "MP308 MP317" || !strings.Contains(text, first) {
		t.Fatalf("day 18: %s", text)
	}
	list = c.list()
	t.Logf("after the deletion:\n%s", list)
	baseLine, _, _ := strings.Cut(list, "\n")
	if !strings.HasPrefix(baseLine, base+" ") || strings.Contains(list, "false") {
		t.Fatalf("the oldest backup is not the good base: %s", list)
	}
	start := strings.Fields(baseLine)[1]
	after := c.files()
	for _, key := range before {
		_, file, _ := strings.Cut(key, "/0000000100000000/")
		old := strings.HasPrefix(key, "backup/main/"+first) || file != "" && file[:24] < start
		if slices.Contains(after, key) == old {
			t.Errorf("%s: old %v, but the opposite in S3", key, old)
		}
	}

	// The first moment that must be possible is right after the base.
	moment := c.Query("select (at + interval '1 minute')::text from days where day = 8")
	if got, err := ask(t.Context(), copyAt(t, c.Database, moment), "select string_agg(day::text, ' ' order by day) from days"); err != nil || got != "2 4 6 8" {
		t.Errorf("the oldest moment has %q, %v", got, err)
	}
	if got, err := ask(t.Context(), copyOf(t, c.Database), "select string_agg(day::text, ' ' order by day) from days"); err != nil || got != "2 4 6 8 10 12 14 16 18" {
		t.Errorf("the newest moment has %q, %v", got, err)
	}
}

// TestInterruptedDeletion loses S3 in the middle of a deletion. All backups that
// stay are good, and the next deletion removes the rest. The backups are
// encrypted.
func TestInterruptedDeletion(t *testing.T) {
	s := S3(t)
	t.Parallel()
	c := newCalendar(t, s, 6, "correct = horse #7")
	days := func(days ...int) {
		t.Helper()
		for _, day := range days {
			if codes, text := c.to(day); codes != "MP308" {
				t.Fatalf("day %d: %s", day, text)
			}
		}
	}
	days(2, 4, 6, 8, 10, 12, 14)
	first := fulls(s)[0]
	rest := func() (n int) {
		for _, key := range c.files() {
			if strings.HasPrefix(key, "backup/main/"+first) {
				n++
			}
		}
		return n
	}
	all := rest()
	var requests atomic.Int32
	s.SetFaults(s3.Fault{Cut: true, Match: func(r *http.Request) bool {
		if r.Method != http.MethodPost || !r.URL.Query().Has("delete") {
			return false
		}
		body, err := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		// The backup deletes files too, and this must work.
		return err == nil && bytes.Contains(body, []byte("backup/main/"+first)) && requests.Add(1) > 2
	}})
	codes, text := c.to(16)
	if s.Affected() == 0 || codes != "MP308 MP318" || !strings.Contains(text, "did not end") {
		t.Fatalf("an interrupted deletion gives: %s", text)
	}
	if n := rest(); n == 0 || n >= all {
		t.Fatalf("%d of %d files stay, so the deletion was not in the middle", n, all)
	}
	t.Logf("%d of %d files stay after the interruption", rest(), all)
	list := c.list()
	if strings.Contains(list, "false") || strings.Contains(list, first) {
		t.Errorf("after the interruption:\n%s", list)
	}
	s.SetFaults()
	second := fulls(s)[len(fulls(s))-2]
	days(18, 20, 22)
	if codes, text := c.to(24); codes != "MP308 MP317" || !strings.Contains(text, second) {
		t.Fatalf("day 24: %s", text)
	}
	if rest() != 0 || len(fulls(s)) != 2 || strings.Contains(c.list(), "false") {
		t.Errorf("%d files stay, full backups %v\n%s", rest(), fulls(s), c.list())
	}
	if got, err := ask(t.Context(), copyOf(t, c.Database), "select count(*)::text from days"); err != nil || got != "12" {
		t.Errorf("the newest moment has %q rows, %v", got, err)
	}
}
