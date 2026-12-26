package s3

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"
)

func TestReadOnlyKey(t *testing.T) {
	s, c := standIn(t)
	c.do(200, "PUT", "x", "", []byte("data"))
	before := s.Objects()
	c.key = "read-only-key"
	c.do(200, "GET", "x", "", nil)
	c.do(200, "GET", "", "list-type=2", nil)
	c.do(403, "PUT", "x", "", []byte("other"))
	c.do(403, "DELETE", "x", "", nil)
	if !maps.Equal(before, s.Objects()) {
		t.Fatal("the read-only key changed the zone")
	}
}

func TestChangedKey(t *testing.T) {
	s, c := standIn(t)
	s.SetKey("new-key")
	c.do(403, "GET", "", "list-type=2", nil)
	c.key = "new-key"
	c.do(200, "GET", "", "list-type=2", nil)
}

func TestUnknownRequestsFail(t *testing.T) {
	_, c := standIn(t)
	c.do(200, "PUT", "x", "", []byte("data"))
	c.do(501, "GET", "x", "acl=", nil)
	c.do(501, "GET", "", "", nil)
	c.do(501, "PUT", "x", "", nil, "If-Match", `"abc"`)
	c.do(501, "PUT", "y", "", nil, "x-amz-copy-source", "/test-zone/x")
}

func TestDirectChanges(t *testing.T) {
	s, c := standIn(t)
	s.Write("a/b", []byte("damaged"))
	if got := c.do(200, "GET", "a/b", "", nil); string(got) != "damaged" {
		t.Fatalf("got %q", got)
	}
	s.Delete("a/b")
	c.do(404, "GET", "a/b", "", nil)
	if _, ok := s.Read("a/b"); ok {
		t.Fatal("the object still exists")
	}
}

// TestDeletedBackup deletes a folder as the backup tool does: all names of the list,
// and a folder comes before its files. In the live answer after such a deletion, only
// the folder itself is left. No run recorded the request.
func TestDeletedBackup(t *testing.T) {
	_, c := standIn(t)
	for _, name := range []string{"a/bundle/1", "a/bundle/2", "a/pg_data/x", "b/1"} {
		c.do(200, "PUT", name, "", []byte("x"))
	}
	body := "<Delete>"
	keys, _ := c.list("a/", "", 1000)
	for _, key := range keys {
		body += "<Object><Key>" + key + "</Key></Object>"
	}
	sum := md5.Sum([]byte(body + "</Delete>"))
	c.do(200, "POST", "", "delete=", []byte(body+"</Delete>"), "Content-MD5", base64.StdEncoding.EncodeToString(sum[:]))
	if left, _ := c.list("", "", 1000); len(keys) != 5 || !slices.Equal(left, []string{"a/", "b/", "b/1"}) {
		t.Errorf("deleted %v, and %v are left", keys, left)
	}
}

// TestListIsStable has files with different times. Tests compare two lists to prove
// that nobody changed the zone.
func TestListIsStable(t *testing.T) {
	s, c := standIn(t)
	for i := range 20 {
		o := newObject([]byte("x"))
		o.modified = o.modified.Add(time.Duration(i) * time.Hour)
		s.put(fmt.Sprintf("a/b/%d", i), o)
	}
	first := c.do(200, "GET", "", "list-type=2", nil)
	for range 20 {
		if next := c.do(200, "GET", "", "list-type=2", nil); !bytes.Equal(first, next) {
			t.Fatalf("the zone did not change, but the list did:\n%s\n%s", first, next)
		}
	}
}
