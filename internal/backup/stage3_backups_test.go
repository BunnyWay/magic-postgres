package backup

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	// Larger than a floating point number can hold.
	testSystemID = uint64(18446744073709551557)
	full1        = "20261206-030000F"
	incr1        = "20261206-030000F_20261207-030000I"
	incr2        = "20261206-030000F_20261208-030000I"
	full2        = "20261213-030000F"
)

// repo builds a repository that is correct, so that a test can damage it.
type repo struct {
	db, archive string
	backups     []string
	files       map[string]int64
	// folders have no file. Bunny S3 keeps them.
	folders []string
}

func backupJSON(label, kind, prior string, first, last int) string {
	stamp := label[max(0, strings.LastIndex(label, "_")+1):][:15]
	when, _ := time.Parse("20060102-150405", stamp)
	quoted, references := "null", "null"
	if prior != "" {
		quoted = fmt.Sprintf("%q", prior)
		references = "[" + quoted + "]"
	}
	return fmt.Sprintf(`{"archive":{"start":"00000001%016X","stop":"00000001%016X"},"backrest":{"format":5,"version":"2.58"},
		"database":{"id":1,"repo-key":1},"error":false,"info":{"size":9,"repository":{"delta":9,"size":9}},"label":%q,
		"prior":%s,"reference":%s,"timestamp":{"start":%d,"stop":%d},"type":%q}`,
		first, last, label, quoted, references, when.Unix(), when.Unix()+60, kind)
}

func wal(n int) string {
	return fmt.Sprintf("archive/main/19-1/0000000100000000/0000000100000000%08X-%040x.gz", n, n)
}

func goodRepo() *repo {
	r := &repo{
		db:      fmt.Sprintf(`{"id":1,"repo-key":1,"system-id":%d,"version":"19"}`, testSystemID),
		archive: `{"database":{"id":1,"repo-key":1},"id":"19-1","max":"000000010000000000000028","min":"000000010000000000000002"}`,
		backups: []string{backupJSON(full1, "full", "", 2, 3), backupJSON(incr1, "incr", full1, 10, 11), backupJSON(incr2, "incr", incr1, 20, 20), backupJSON(full2, "full", "", 30, 31)},
		files:   map[string]int64{"archive/main/archive.info": 5, "backup/main/backup.info": 5},
	}
	for _, label := range []string{full1, incr1, incr2, full2} {
		r.files["backup/main/"+label+"/backup.manifest"] = 9
		r.files["backup/main/"+label+"/bundle/1"] = 9
	}
	for n := 2; n <= 40; n++ {
		r.files[wal(n)] = 1
	}
	return r
}

func (r *repo) inspect(want Want) Repository {
	info, files := r.answers()
	return Inspect(info, "", files, want)
}

func (r *repo) answers() (history, listing Output) {
	var files []string
	for name, size := range r.files {
		files = append(files, fmt.Sprintf(`%q:{"type":"file","size":%d,"time":1}`, name, size))
	}
	for _, name := range r.folders {
		files = append(files, fmt.Sprintf(`%q:{"type":"path"}`, name))
	}
	code, message := 0, "ok"
	if len(r.backups) == 0 {
		code, message = 2, "no valid backups"
	}
	return info(code, message, r.db, r.archive, strings.Join(r.backups, ",")), ok("{" + strings.Join(files, ",") + "}")
}

var ours = Want{SystemID: testSystemID, Major: "19", SegmentSize: mb}

func (r Repository) labels(good bool) (out []string) {
	for _, b := range r.Backups {
		if (b.Problem == "") == good {
			out = append(out, b.Label)
		}
	}
	return out
}

func TestIdentity(t *testing.T) {
	second := fmt.Sprintf(`,{"id":2,"repo-key":1,"system-id":%d,"version":"19"}`, 77)
	for name, c := range map[string]struct {
		want  Want
		db    string
		state State
	}{
		"ours":             {ours, "", Usable},
		"empty volume":     {Want{Major: "19"}, "", Usable},
		"different system": {Want{SystemID: testSystemID - 1, Major: "19"}, "", Foreign},
		"different major":  {Want{Major: "20"}, "", OtherMajor},
		"major is missing": {Want{SystemID: testSystemID}, "", Unknown},
		"ours is only old": {ours, second, Foreign},
		"no identity":      {ours, "none", Unknown},
		"number is a text": {ours, "text", Unknown},
	} {
		r := goodRepo()
		switch c.db {
		case "none":
			r.db = `{"id":1,"version":"19"}`
		case "text":
			r.db = `{"id":1,"system-id":"x","version":"19"}`
		default:
			r.db += c.db
		}
		if got := r.inspect(c.want).State; got != c.state {
			t.Errorf("%s: %v, want %v", name, got, c.state)
		}
	}
}

func TestGoodBackups(t *testing.T) {
	r := goodRepo().inspect(ours)
	if want := []string{full1, incr1, incr2, full2}; !slices.Equal(r.labels(true), want) {
		t.Fatalf("%v, want %v; %+v", r.labels(true), want, r.Backups)
	}
	b := r.Backups[1]
	if b.Full() || !r.Backups[0].Full() || b.First.String() != "00000001000000000000000A" || b.Last.String() != "00000001000000000000000B" ||
		!b.Start.Equal(time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)) || b.Stop.Sub(b.Start) != time.Minute {
		t.Errorf("%+v", b)
	}
	if r.SystemID != testSystemID || r.Major != "19" || r.ArchiveID != "19-1" || len(r.Abandoned) != 0 {
		t.Errorf("%+v", r)
	}
}

func TestDamagedBackups(t *testing.T) {
	manifest := func(label string) string { return "backup/main/" + label + "/backup.manifest" }
	for name, c := range map[string]struct {
		damage func(*repo)
		good   []string
	}{
		"manifest is missing": {func(r *repo) { delete(r.files, manifest(incr2)) }, []string{full1, incr1, full2}},
		"manifest is empty":   {func(r *repo) { r.files[manifest(full2)] = 0 }, []string{full1, incr1, incr2}},
		// The tool does not see this. Its "expire" then keeps this backup, and
		// deletes the good ones.
		"data is missing":   {func(r *repo) { delete(r.files, "backup/main/"+full2+"/bundle/1") }, []string{full1, incr1, incr2}},
		"data is too short": {func(r *repo) { r.files["backup/main/"+full2+"/bundle/1"] = 8 }, []string{full1, incr1, incr2}},
		// The later backups need the earlier ones.
		"base is damaged":   {func(r *repo) { delete(r.files, manifest(full1)) }, []string{full2}},
		"middle is damaged": {func(r *repo) { delete(r.files, manifest(incr1)) }, []string{full1, full2}},
		"base is gone":      {func(r *repo) { r.backups = r.backups[1:] }, []string{full2}},
		"data errors": {func(r *repo) {
			r.backups[3] = backupJSON(full2, "full", "", 30, 31)
			r.backups[3] = strings.Replace(r.backups[3], `"error":false`, `"error":true`, 1)
		}, []string{full1, incr1, incr2}},
		// Without page checks, the tool does not know it. That is not damage.
		"error is not known":   {func(r *repo) { r.backups[3] = strings.Replace(r.backups[3], `"error":false,`, "", 1) }, []string{full1, incr1, incr2, full2}},
		"changes are missing":  {func(r *repo) { delete(r.files, wal(31)) }, []string{full1, incr1, incr2}},
		"changes are empty":    {func(r *repo) { r.files[wal(2)] = 0 }, []string{full2}},
		"changes did not come": {func(r *repo) { r.archive = strings.Replace(r.archive, `0028`, `001E`, 1) }, []string{full1, incr1, incr2}},
		"changes are deleted":  {func(r *repo) { r.archive = strings.Replace(r.archive, `0002"`, `0005"`, 1) }, []string{full2}},
		"no change files":      {func(r *repo) { r.archive = "" }, nil},
		"changes, two versions": {func(r *repo) {
			r.files[strings.Replace(wal(30), "1e.gz", "ff.gz", 1)] = 1
		}, []string{full1, incr1, incr2}},
		"wrong type":  {func(r *repo) { r.backups[3] = backupJSON(full2, "incr", "", 30, 31) }, []string{full1, incr1, incr2}},
		"wrong order": {func(r *repo) { r.backups[3] = backupJSON(full2, "full", "", 31, 30) }, []string{full1, incr1, incr2}},
		"without archive": {func(r *repo) {
			r.backups[3] = strings.Replace(r.backups[3], fmt.Sprintf(`"stop":"00000001%016X"`, 31), `"stop":null`, 1)
		}, []string{full1, incr1, incr2}},
		"two timelines": {func(r *repo) {
			r.archive = strings.Replace(r.archive, `"max":"00000001`, `"max":"00000002`, 1)
			r.backups[3] = strings.Replace(r.backups[3], `"stop":"00000001`, `"stop":"00000002`, 1)
			r.files[strings.ReplaceAll(wal(31), "00000001000000", "00000002000000")] = 1
		}, []string{full1, incr1, incr2}},
		"other database": {func(r *repo) { r.backups[3] = strings.Replace(r.backups[3], `{"id":1,`, `{"id":2,`, 1) }, []string{full1, incr1, incr2}},
		"no end": {func(r *repo) {
			end := time.Date(2026, 12, 13, 3, 1, 0, 0, time.UTC).Unix()
			r.backups[3] = strings.Replace(r.backups[3], fmt.Sprintf(`"stop":%d`, end), `"stop":0`, 1)
		}, []string{full1, incr1, incr2}},
	} {
		r := goodRepo()
		c.damage(r)
		got := r.inspect(ours)
		if !slices.Equal(got.labels(true), c.good) {
			t.Errorf("%s: good are %v, want %v", name, got.labels(true), c.good)
		}
		if want := map[bool]State{true: Usable, false: Incomplete}[len(c.good) > 0]; got.State != want {
			t.Errorf("%s: %v, want %v", name, got.State, want)
		}
	}
}

func TestAbandonedBackup(t *testing.T) {
	r := goodRepo()
	r.files["backup/main/20261214-030000F/backup.manifest.copy"] = 9
	r.files["backup/main/20261214-030000F/bundle/1"] = 9
	r.files["backup/main/backup.history/2026/"+full1+".manifest.gz"] = 9
	got := r.inspect(ours)
	if want := []string{"20261214-030000F"}; !slices.Equal(got.Abandoned, want) || got.State != Usable {
		t.Errorf("%v, want %v", got.Abandoned, want)
	}

	r = goodRepo()
	r.backups = nil
	if got := r.inspect(ours); got.State != Incomplete || len(got.Abandoned) != 4 {
		t.Errorf("no complete backup: %v, %v", got.State, got.Abandoned)
	}
}

func TestListingOfOnlyTheBackups(t *testing.T) {
	r := goodRepo()
	answer := info(0, "ok", r.db, r.archive, strings.Join(r.backups, ","))
	files := ok(fmt.Sprintf(`{"%[1]s/backup.manifest":{"type":"file","size":1},"%[1]s/bundle/1":{"type":"file","size":9}}`, full2))
	got := Inspect(answer, "backup/main", files, ours)
	if !slices.Equal(got.labels(true), []string{full2}) {
		t.Errorf("%v", got.labels(true))
	}
	if got := Inspect(answer, "archive", files, ours); got.State != Unknown {
		t.Errorf("a listing without the backups: %v", got.State)
	}
}
