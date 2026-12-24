package restore

import (
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/restore"
)

// files lists the objects of the change files, in their order.
func files(s *store) (keys []string) {
	for key := range s.Objects() {
		if strings.Contains(key, "/0000000100000000/") && !strings.HasSuffix(key, ".backup") {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// middle returns a change file that a replay needs after the backup.
func middle(t *testing.T, s *store) (key string, content []byte) {
	t.Helper()
	all := files(s)
	key = all[len(all)*2/3]
	content, _ = s.Read(key)
	return key, content
}

func damage(content []byte) []byte {
	out := bytes.Clone(content)
	out[len(out)/2] ^= 0xff
	return out
}

// cut deletes everything after the last full change file, as after a loss of the
// volume under load. It can also damage this file, and give it a name with the
// correct checksum.
func cut(t *testing.T, s *store, damaged bool) {
	t.Helper()
	all := files(s)
	for _, key := range slices.Backward(all) {
		content, _ := s.Read(key)
		r, err := gzip.NewReader(bytes.NewReader(content))
		if err != nil {
			t.Fatal(err)
		}
		plain, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		// The last files are almost empty.
		if bytes.Count(plain[len(plain)*3/4:], []byte{0}) > len(plain)/8 {
			continue
		}
		if damaged {
			plain = damage(plain)
			var packed bytes.Buffer
			w := gzip.NewWriter(&packed)
			w.Write(plain)
			w.Close()
			s.Delete(key)
			s.Write(fmt.Sprintf("%s-%x.gz", key[:strings.LastIndex(key, "-")], sha1.Sum(plain)), packed.Bytes())
		}
		for _, later := range all[slices.Index(all, key)+1:] {
			s.Delete(later)
		}
		return
	}
	t.Fatal("no full change file")
}

// TestDamagedPage has a real backup of a database with a damaged page. The
// backup tool ends with 0.
func TestDamagedPage(t *testing.T) {
	t.Parallel()
	s := newS3(t)
	d := source(t, s)
	d.sql("create table a as select n, md5(n::text) from generate_series(1, 20000) n; checkpoint")
	file := d.sql("select pg_relation_filepath('a')")
	if out, err := d.Exec("bash", "-c", "printf XXXXXXXX | dd of="+data+"/"+file+" bs=1 seek=12000 conv=notrunc"); err != nil {
		t.Fatal(err, out)
	}
	d.tool("backup", "--type=full")
	d.uploaded()

	t.Run("the engine refuses the backup", func(t *testing.T) {
		t.Parallel()
		refused(t, target(t, s, readKey).restore(setup{}), restore.ReasonDamaged)
	})
	t.Run("the tool warns and ends with 0", func(t *testing.T) {
		t.Parallel()
		o := setup{}
		o.Change.Damaged = true
		r := target(t, s, readKey).restore(o)
		refused(t, r, restore.ReasonTool)
		if !strings.Contains(r.Cause, "WARN: restore command encountered page checksum error(s) in 1 file(s)") || strings.Contains(r.Cause, "exit status") {
			t.Errorf("this is not a warning with exit code 0: %s", r.Cause)
		}
	})
}
