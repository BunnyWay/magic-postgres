package retention

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// changes records each request that is not a read, before the next handler.
type changes struct {
	next http.Handler
	// root is removed from the names.
	root string
	// cut is the first request that never arrives. Zero cuts nothing.
	cut int
	die func()
	// refuse returns true for a request that must not arrive.
	refuse func(method, key string) bool

	mu      sync.Mutex
	seen    []string
	refused []string
}

func (c *changes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		c.next.ServeHTTP(w, r)
		return
	}
	_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	key = strings.TrimPrefix(key, c.root)
	method := r.Method
	if r.URL.Query().Has("delete") {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxFile))
		if err != nil {
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		method, key = http.MethodDelete, "many files"
	}
	c.mu.Lock()
	c.seen = append(c.seen, method+" "+key)
	n := len(c.seen)
	bad := c.refuse != nil && c.refuse(method, key)
	if bad {
		c.refused = append(c.refused, method+" "+key)
	}
	c.mu.Unlock()
	if bad {
		http.Error(w, "not permitted", http.StatusForbidden)
		return
	}
	if c.cut > 0 && n >= c.cut {
		if n == c.cut {
			c.die()
		}
		panic(http.ErrAbortHandler)
	}
	c.next.ServeHTTP(w, r)
}

func (c *changes) list() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.seen)
}

var listed = regexp.MustCompile(`(?m)^(\d{8}-\d{6}F(?:_\d{8}-\d{6}[DI])?)=`)

// lists returns the backups in the two files of the tool.
func (r *rehearsal) lists() (both [2][]string) {
	r.t.Helper()
	for i, name := range []string{"backup.info", "backup.info.copy"} {
		text, ok := r.store.Read(r.fixture.Root() + backups + name)
		if !ok {
			r.t.Fatal(name, " is gone")
		}
		for _, m := range listed.FindAllSubmatch(text, -1) {
			both[i] = append(both[i], string(m[1]))
		}
	}
	return both
}

// content returns all files of the zone, without the markers of folders.
func (r *rehearsal) content() map[string][]byte {
	r.t.Helper()
	all := map[string][]byte{}
	for full := range r.store.Objects() {
		if strings.HasSuffix(full, "/") {
			continue
		}
		key, ok := strings.CutPrefix(full, r.fixture.Root())
		if !ok {
			r.t.Fatalf("%s is outside of the repository", full)
		}
		all[key], _ = r.store.Read(full)
	}
	return all
}

// back makes the next backup with the real clock, and with the schedule of the product.
// The deletion is off. After it, the fixture has the new files too.
func (r *rehearsal) back(offset time.Duration) (label string) {
	t, f := r.t, r.fixture
	t.Helper()
	before := r.content()
	// The backup must not repair anything by a deletion or by a change of an old file.
	g := &changes{next: r.store, root: f.Root(), refuse: func(method, key string) bool {
		_, old := before[key]
		// The tool always deletes this link before a new one. S3 has no links, so it is not there.
		if method == http.MethodDelete {
			return old || key != backups+"latest"
		}
		// The tool writes archive.info again. The comparison below proves that it is the same.
		return old && !slices.Contains(r.selection.Info, key) && !strings.HasPrefix(key, archive+"archive.info")
	}}
	c := r.expirer(g)
	shell(t, c, "pg_ctl -D "+data+" -w -l /tmp/postgres.log start >/dev/null")
	query(t, c, "insert into days select max(day) + 1 from days")
	out, err := c.Exec("/inside", "step", data, offset.String())
	t.Logf("the next backup says: %s", strings.ReplaceAll(out, "\n", " | "))
	if err != nil || !strings.HasPrefix(out, message.BackupDone.Code+" ") {
		t.Fatalf("no backup: %v, refused %q", err, g.refused)
	}
	query(t, c, "insert into days select max(day) + 1 from days")
	arrived(t, c)
	rows := query(t, c, rows)
	shell(t, c, "pg_ctl -D "+data+" -w -m fast stop >/dev/null")
	if len(g.refused) > 0 {
		t.Fatalf("the backup is not only new files: %q", g.refused)
	}

	after := r.content()
	f.Objects = nil
	for key, now := range after {
		f.Objects = append(f.Objects, object(key, now))
	}
	for key, old := range before {
		if !slices.Contains(r.selection.Info, key) && !bytes.Equal(old, after[key]) {
			t.Fatalf("the backup changed %s", key)
		}
	}
	lists := r.lists()
	label = lists[0][len(lists[0])-1]
	first := shell(t, c, `pgbackrest --config=/run/magic-postgres/backup.conf --stanza=main --set=`+label+` info | sed -n 's/^ *wal start\/stop: \([0-9A-F]*\) .*/\1/p'`)
	f.Backups = append(slices.Clone(f.Backups), Backup{Label: label, First: first, Start: time.Now(), Stop: time.Now()})
	f.Moments = slices.Clone(f.Moments)
	f.Moments[1].Rows = rows
	s, err := f.Select(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if s.Base != r.selection.Base || !slices.Equal(s.Old, r.selection.Old) {
		t.Fatal("the new backup changes the selection")
	}
	r.fixture, r.selection = f, s
	return label
}

// expire runs one deletion of the product in a new container on the same volume.
func (r *rehearsal) expire(days int, permitted bool) (out string, seen []string) {
	r.t.Helper()
	g := r.gate()
	g.Expire = permitted
	g.Fixture.Days = days
	c := &changes{next: g, root: r.fixture.Root()}
	keep := r.fixture.Days
	r.fixture.Days = days
	box := r.expirer(c)
	r.fixture.Days = keep
	out, err := box.Exec("/inside", "expire", data, r.fixture.Phrase(testZone))
	if err != nil || g.Refused() != "" {
		r.t.Fatalf("the deletion gives: %v, gate %q: %s", err, g.Refused(), out)
	}
	return out, c.list()
}

// known is the result of the product today: it cannot read the answer of the tool for a full
// backup without incremental ones, so it never deletes it. RETENTION_PATCHED=1 is for a build
// with the correction. Remove it, and each "alone", when the product has the correction.
var known = os.Getenv("RETENTION_PATCHED") == ""

func fixture(t *testing.T, offsets []int) (r rehearsal, content map[string][]byte) {
	t.Helper()
	docker.Need(t)
	image := os.Getenv("RETENTION_TEST_IMAGE")
	if image == "" {
		image = docker.Build(t, "../../..")
	}
	a, inside, volume := newAuthority(t), program(t), docker.Volume(t)
	f, content := makeFixture(t, a, image, inside, volume, offsets)
	s, err := f.Select(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("old %v, base %s, %d files to delete, %d to keep", s.Old, s.Base.Label, len(s.Delete), len(s.Keep))
	return rehearsal{t, a, image, inside, f, s, nil, nil, volume}, content
}

// upload makes a new zone with the fixture.
func (r *rehearsal) upload(content map[string][]byte) {
	r.t.Helper()
	var err error
	if r.store, err = s3.Start(testZone, testKey, ""); err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(r.store.Close)
	r.zone, err = Local(fmt.Sprintf("127.0.0.1:%d", r.authority.serve(r.t, r.store)), testZone, testKey, s3.Region, r.authority.pem)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.zone.Upload(r.t.Context(), r.fixture, content); err != nil {
		r.t.Fatal(err)
	}
}

// TestFullBackupAlone has no interruption. The oldest full backup has no incremental one.
func TestFullBackupAlone(t *testing.T) {
	r, content := fixture(t, append([]int{-34}, offsets...))
	r.upload(content)
	if strings.Contains(r.selection.Old[1], "_") {
		t.Fatalf("the oldest full backup is not alone: %v", r.selection.Old)
	}
	r.dryRun()
	if known {
		r.refuses()
	} else {
		out, _ := r.expire(keepDays, true)
		r.gone(out)
	}
	r.restores()
}

// TestNextBackup kills the container at each change until the new lists of backups are
// complete. It separates two results: the refusal, which changes nothing, and the next
// backup, which can make the deletion work again. The test repairs nothing itself.
func TestNextBackup(t *testing.T) {
	base, content := fixture(t, offsets)
	for _, x := range []struct {
		name string
		// cut is the first change that never arrives.
		cut int
		// later is the time of the schedule for the next backup. Zero needs no backup.
		later time.Duration
		// alone tells that the next backup removes only the incremental backup from the
		// list. The full one then stays there alone.
		alone bool
	}{
		{"one file deleted", 2, day, true},
		{"one manifest deleted", 3, day, true},
		{"three files deleted", 4, day, false},
		{"all manifests deleted", 5, day, false},
		{"all manifests deleted, next is full", 5, 5 * day, false},
		{"only backup.info is new", 6, 0, false},
	} {
		t.Run(x.name, func(t *testing.T) {
			own := docker.Volume(t)
			copied := docker.Start(t, docker.Options{Image: base.image, Entrypoint: "cp", Args: []string{"-a", "/from/.", "/to/"}, Volumes: map[string]string{base.volume: "/from", own: "/to"}})
			if code := copied.Wait(time.Minute); code != 0 {
				t.Fatal("the copy of the volume fails")
			}
			r := base
			r.t, r.volume = t, own
			r.upload(content)
			r.next(x.cut, x.later, x.alone)
		})
	}
}

func (r *rehearsal) next(cut int, later time.Duration, alone bool) {
	t := r.t
	// 1. The death.
	var c *docker.Container
	g := r.gate()
	w := &changes{next: g, root: r.fixture.Root(), cut: cut, die: func() { c.Kill() }}
	c = r.expirer(w)
	out, err := c.Exec("/inside", "expire", data, r.fixture.Phrase(testZone))
	if err == nil || len(w.list()) < cut || g.Refused() != "" {
		t.Fatalf("no interruption: %v, %q, gate %q: %s", err, w.list(), g.Refused(), out)
	}
	c.Wait(30 * time.Second)
	t.Logf("arrived: %q, cut: %q", w.list()[:cut-1], w.list()[cut-1])
	left, err := r.zone.Audit(t.Context(), r.fixture, r.selection, false)
	if err != nil {
		t.Fatal("after the interruption: ", err)
	}
	if want := len(r.selection.Delete) - min(cut-1, 4); left != want {
		t.Fatalf("%d old files are there, want %d", left, want)
	}
	r.restores()
	r.dryRun()

	// 2. The next deletion, without a new backup.
	if later == 0 {
		out, _ := r.expire(keepDays, true)
		r.gone(out)
		r.restores()
		return
	}
	r.refuses()

	// 3. The next backup, with the deletion off.
	old := r.selection.Old
	label := r.back(later)
	lists := r.lists()
	t.Logf("new backup %s; list: %v", label, lists[0])
	if !slices.Equal(lists[0], lists[1]) || slices.Contains(lists[0], old[1]) || slices.Contains(lists[0], old[0]) != alone {
		t.Fatalf("the lists after the backup are not the known ones: %v", lists)
	}
	if len(r.selection.Delete) != left {
		t.Fatalf("the backup changed the old files: %d, want %d", len(r.selection.Delete), left)
	}
	r.restores()
	r.dryRun()

	// 4. The next deletion.
	if alone && known {
		r.refuses()
		// One more backup, and a full one, does not help.
		r.back(5 * day)
		r.refuses()
		r.restores()
		return
	}
	if !alone {
		// With 12 days, the second old full backup must stay. The rest of the first one
		// then stays too, and no message tells it.
		if out, seen := r.expire(12, false); out != "" || len(seen) > 0 {
			t.Errorf("with 12 days, the deletion says %q, and changes %q", out, seen)
		}
	}
	out, _ = r.expire(keepDays, true)
	r.gone(out)
	r.restores()
}

// refuses proves that the deletion changes nothing.
func (r *rehearsal) refuses() {
	r.t.Helper()
	before := r.content()
	out, seen := r.expire(keepDays, true)
	r.t.Logf("REFUSED: %s", out)
	if !strings.HasPrefix(out, message.BackupsKept.Code+" ") || !strings.Contains(out, "wants to delete something different") || strings.Contains(out, "\n") {
		r.t.Error("this is not the known refusal")
	}
	if len(seen) > 0 || !same(before, r.content()) {
		r.t.Errorf("the refusal changes files: %q", seen)
	}
}

// gone proves the end: no old file, and the same kept files.
func (r *rehearsal) gone(out string) {
	r.t.Helper()
	r.t.Logf("DELETED: %s", strings.ReplaceAll(out, "\n", " | "))
	if !strings.Contains(out, message.BackupsDeleted.Code+" ") || strings.Contains(out, message.BackupsKept.Code+" ") || strings.Contains(out, message.DeletionWrong.Code+" ") {
		r.t.Error("the deletion does not work")
	}
	if left, err := r.zone.Audit(r.t.Context(), r.fixture, r.selection, true); err != nil {
		r.t.Errorf("after the end, %d old files: %v", left, err)
	}
}

// dryRun logs the answer of the tool for the oldest full backup in the list. The options are
// those of the product. The gate permits only reads.
func (r *rehearsal) dryRun() {
	r.t.Helper()
	list, fulls := r.lists()[0], 0
	for _, label := range list {
		if !strings.Contains(label, "_") {
			fulls++
		}
	}
	g := r.gate()
	g.Expire = false
	out := shell(r.t, r.expirer(g), fmt.Sprintf(`pgbackrest --config=/run/magic-postgres/backup.conf --stanza=main expire --set=%s \
		--repo1-retention-full-type=count --repo1-retention-full=9999999 --repo1-retention-archive-type=full --repo1-retention-archive=%d \
		--log-level-console=detail --dry-run 2>&1 | grep -E 'WARN|ERROR|adhoc|remove expired' | cut -d' ' -f3- || true`, list[0], fulls-1))
	r.t.Logf("the tool says in a dry run:\n%s", out)
	if g.Refused() != "" {
		r.t.Errorf("the dry run is not only a read: %s", g.Refused())
	}
}

func same(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for key, data := range a {
		if other, ok := b[key]; !ok || !bytes.Equal(data, other) {
			return false
		}
	}
	return true
}
