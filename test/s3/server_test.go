package s3

import (
	"maps"
	"testing"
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
