package scale

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/reference"
)

// script runs the text with the psql of the container, like a detached job does.
func script(t *testing.T, d *reference.Database, text string, more ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("docker", append([]string{"exec", "-i", "-u", "postgres", d.ID, "psql", "-X", "-U", "postgres", "-d", "postgres", "-f", "-"}, more...)...)
	cmd.Stdin = strings.NewReader(text)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func scan(t *testing.T, d *reference.Database, text string, more ...string) Scan {
	t.Helper()
	out, err := script(t, d, text, more...)
	if err != nil {
		t.Fatalf("%v\n%.2000s", err, out)
	}
	s, err := ParseScan(out)
	if err != nil {
		t.Fatalf("%v\n%.2000s", err, out)
	}
	return s
}

func loadScript(t *testing.T, l Layout, first, last int) string {
	t.Helper()
	text, err := LoadScript(l, first, last, 32)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// TestScripts compares the scripts with the functions that they replace.
func TestScripts(t *testing.T) {
	d := database(t)
	l := Layout{Version: LayoutVersion, Seed: "magic", Chunks: 2}
	first := scan(t, d, loadScript(t, l, 0, 1))
	if first.WAL < chunkSize/2 || len(first.digests) > 0 {
		t.Errorf("the first part: %+v", first)
	}
	if out, err := script(t, d, loadScript(t, l, 0, 1)); err == nil || !strings.Contains(out, "ERROR:  42P06") {
		t.Errorf("the load started again: %v %q", err, out)
	}
	m, err := scan(t, d, loadScript(t, l, 1, 2)).Manifest("run", l)
	if err != nil || !reflect.DeepEqual(m.Digests[:3], firstChunk) {
		t.Fatalf("%v\n%+v", err, m)
	}
	// The functions accept the data of the scripts, and see the same.
	again := load(t, d.DSN(), l, 1)
	again.Run, again.Data = m.Run, m.Data
	if !reflect.DeepEqual(again, m) {
		t.Errorf("the manifests are different:\n%+v\n%+v", again, m)
	}
	if s := scan(t, d, ArchivedScript()); s.Ended.IsZero() {
		t.Errorf("%+v", s)
	}

	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	send := func(_ context.Context, n int64) error {
		if n == 2 {
			return errors.New("no answer")
		}
		out, err := script(t, d, OrderScript(), "-v", "n="+string(rune('0'+n)))
		if err == nil && out != "confirmed="+string(rune('0'+n))+"\n" {
			err = errors.New(out)
		}
		return err
	}
	if err := WriteEach(t.Context(), journal, 3, send); err != nil {
		t.Fatal(err)
	}
	// One command writes the orders 4 to 6, and the answer for order 5 is lost.
	b, err := OpenBatches(journal)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := b.Write(3, func(first, last int64) map[int64]bool {
		out, err := script(t, d, BatchScript(first, last, time.Millisecond))
		if err != nil || out != "confirmed=4\nconfirmed=5\nconfirmed=6\n" {
			t.Fatalf("%v %q", err, out)
		}
		return map[int64]bool{4: true, 6: true}
	}); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	j, err := ReadJournal(journal)
	if err != nil || len(j.Orders) != 6 || !j.Orders[1].Confirmed.IsZero() || j.Orders[2].Confirmed.IsZero() {
		t.Fatalf("%+v %v", j, err)
	}

	check, err := CheckScript(l)
	if err != nil {
		t.Fatal(err)
	}
	s := scan(t, d, check)
	r, err := s.Result(m, nil)
	want, err2 := Verify(t.Context(), d.DSN(), m, nil, nil)
	if err != nil || err2 != nil || len(r.Problems) > 0 || !reflect.DeepEqual(r.Server, want.Server) || r.Manifest != want.Manifest {
		t.Errorf("%v %v\n%#v\n%#v", err, err2, r, want)
	}
	// The catalog can grow a little between the two.
	if a, b := r.Size-want.Size, r.Data-want.Data; a.abs() > 1e6 || b.abs() > 1e6 {
		t.Errorf("the sizes are different: %d and %d bytes", a, b)
	}
	if got := s.Lacks(j, time.Now()); len(got) > 0 {
		t.Errorf("missing: %v", got)
	}
	if loss := s.Orders(j, time.Time{}); len(loss.Problems) > 0 || loss.Confirmed != 4 || loss.Uncertain != 2 || loss.Missing != 0 {
		t.Errorf("%+v", loss)
	}
	if r, _ := s.Result(m, &r); len(r.Problems) != 1 || !strings.Contains(r.Problems[0], "not a restored copy") {
		t.Errorf("the source counts as a copy: %q", r.Problems)
	}

	c := connect(t, d.DSN())
	for _, sql := range []string{
		"update magic_scale.documents set body = 'x' where id = 17001", "delete from magic_scale.files where id = 5",
		"insert into magic_scale.events values (999999999, 1, 1, 'x')", "delete from magic_scale.orders where n = 1",
		"update pg_index set indisvalid = false where indexrelid = 'magic_scale.events_code'::regclass",
	} {
		if _, err := c.Exec(t.Context(), sql); err != nil {
			t.Fatal(sql, err)
		}
	}
	s = scan(t, d, check)
	r, err = s.Result(m, nil)
	got := strings.Join(r.Problems, "\n")
	for _, want := range []string{"chunk 1 of documents", "chunk 0 of files", "1 unknown rows", "1 of 7 indexes are not valid"} {
		if err != nil || !strings.Contains(got, want) {
			t.Errorf("%v: no %q in\n%s", err, want, got)
		}
	}
	if got := s.Lacks(j, time.Now()); !slices.Equal(got, []int64{1}) || len(s.Lacks(j, j.Orders[0].Confirmed)) > 0 {
		t.Errorf("missing: %v", got)
	}
	if got := strings.Join(s.Orders(j, time.Time{}).Problems, "\n"); !strings.Contains(got, "missing without a volume loss") || !strings.Contains(got, "1 accounts") {
		t.Error(got)
	}
}

// parts runs a script like parts.sh in the host driver, and sorts the lines of the chunks.
func parts(t *testing.T, d *reference.Database, text string) string {
	t.Helper()
	const count = 3
	step := func(first, middle, last string, part int) string {
		out, err := script(t, d, text, "-v", "first="+first, "-v", "middle="+middle, "-v", "last="+last, "-v", fmt.Sprint("parts=", count), "-v", fmt.Sprint("part=", part))
		if err != nil {
			t.Errorf("%v\n%.2000s", err, out)
		}
		return out
	}
	begin := step("on", "off", "off", 0)
	var group sync.WaitGroup
	out := make([]string, count)
	for part := range count {
		group.Go(func() { out[part] = step("off", "on", "off", part) })
	}
	group.Wait()
	lines := strings.SplitAfter(strings.Join(out, ""), "\n")
	slices.SortFunc(lines, func(a, b string) int {
		number := func(s string) (n int) { fmt.Sscanf(s, "chunk=%d", &n); return n }
		return number(a) - number(b)
	})
	return begin + strings.Join(lines, "") + step("off", "off", "on", 0)
}

// TestParts loads and checks with several connections. The data and the result must be the
// same as with one connection.
func TestParts(t *testing.T) {
	d := database(t)
	l := Layout{Version: LayoutVersion, Seed: "magic", Chunks: 6}
	text, err := LoadParts(l, 5)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := ParseScan(parts(t, d, text)); err != nil || len(s.digests) > 0 {
		t.Fatalf("%+v %v", s, err)
	}
	usual := false
	if err := connect(t, d.DSN()).QueryRow(t.Context(), "select count(*) = 0 from pg_file_settings where sourcefile like '%.auto.conf' and name like '%wal_size'").Scan(&usual); err != nil || !usual {
		t.Errorf("the load does not remove its settings: %v", err)
	}
	m, err := scan(t, d, loadScript(t, l, 5, 6)).Manifest("run", l)
	if err != nil {
		t.Fatal(err)
	}
	if want, err := Verify(t.Context(), d.DSN(), m, nil, nil); err != nil || len(want.Problems) > 0 {
		t.Fatalf("%v %v", want.Problems, err)
	}
	if err := (Spec{Size: l.Size()}).CheckSize(m.Data); err != nil {
		t.Error(err)
	}
	one, err := CheckScript(l)
	several, err2 := CheckParts(l)
	if err != nil || err2 != nil {
		t.Fatal(err, err2)
	}
	compare := func() Result {
		t.Helper()
		a, err := scan(t, d, one).Result(m, nil)
		out, err2 := ParseScan(parts(t, d, several))
		if err != nil || err2 != nil {
			t.Fatal(err, err2)
		}
		b, err := out.Result(m, nil)
		if a.Size, b.Size, a.Data, b.Data = 0, 0, 0, 0; err != nil || !reflect.DeepEqual(a, b) {
			t.Errorf("%v\n%+v\n%+v", err, a, b)
		}
		return b
	}
	if r := compare(); len(r.Problems) > 0 {
		t.Error(r.Problems)
	}
	c := connect(t, d.DSN())
	if _, err := c.Exec(t.Context(), "delete from magic_scale.documents where id = 70000"); err != nil {
		t.Fatal(err)
	}
	if r := compare(); len(r.Problems) != 1 || !strings.Contains(r.Problems[0], "chunk 4 of documents is different: 16999 rows") {
		t.Errorf("a missing row gives %q", r.Problems)
	}
}

func TestScriptArguments(t *testing.T) {
	l := Layout{Version: LayoutVersion, Seed: `it's \ %`, Chunks: 3}
	for _, c := range [][3]int{{-1, 1, 9}, {1, 1, 9}, {0, 4, 9}, {0, 3, 0}} {
		if _, err := LoadScript(l, c[0], c[1], c[2]); err == nil {
			t.Errorf("accepted %v", c)
		}
	}
	// The seed is only in the layout with quotes, and as hexadecimal numbers.
	if text := loadScript(t, l, 0, 3); strings.Count(text, "it") < 1 || strings.Contains(text, "it's") || !strings.Contains(text, "697427732") {
		t.Error("the seed is not quoted")
	}
}

func TestParseScan(t *testing.T) {
	const good = "began=2026-12-25T10:00:00.000Z\nended=2026-12-25T10:00:09.500Z\nwal_written=7\ncomplete=yes\n"
	s, err := ParseScan(good)
	if err != nil || s.WAL != 7 || s.Ended.Sub(s.Began) != 9500*time.Millisecond {
		t.Fatalf("%+v %v", s, err)
	}
	const check = "began=2026-12-25T10:00:00.000Z\nserver=1|7|x\nusage=1 2 3\noutside=0\nindexes=7 0\norders=\nwrong=0 0\nended=2026-12-25T10:00:00.000Z\ncomplete=yes\n"
	if s, err := ParseScan(check); err != nil || !s.checked {
		t.Fatalf("%+v %v", s, err)
	}
	if s, err := ParseScan(strings.Replace(check, "orders=", "orders=1-3 7", 1)); err != nil || !reflect.DeepEqual(s.orders, map[int64]bool{1: true, 2: true, 3: true, 7: true}) {
		t.Fatalf("%v %v", s.orders, err)
	}
	for name, text := range map[string]string{
		"wrong range":      strings.Replace(check, "orders=", "orders=3-1", 1),
		"endless range":    strings.Replace(check, "orders=", "orders=1-900000000000000000", 1),
		"empty":            "",
		"no end":           strings.Replace(good, "complete=yes\n", "", 1),
		"more":             good + "waiting=1\n",
		"twice":            "began=2026-12-25T10:00:00.000Z\n" + good,
		"other line":       "hunter2=1\n" + good,
		"no name":          "hunter2\n" + good,
		"error":            "psql:x:1: ERROR:  hunter2\n" + good,
		"negative":         strings.Replace(good, "=7", "=-7", 1),
		"end before start": strings.Replace(good, "ended=2026", "ended=2025", 1),
		"damaged chunk":    "chunk=1 2:3\n" + good,
		"no server":        strings.Replace(check, "server=1|7|x\n", "", 1),
		"no indexes":       strings.Replace(check, "indexes=7 0\n", "", 1),
		"damaged orders":   strings.Replace(check, "orders=", "orders=hunter2", 1),
	} {
		if _, err := ParseScan(text); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func (b Bytes) abs() Bytes { return max(b, -b) }
