// Package retention proves the deletion of old backups on one isolated place in
// Bunny Storage. The program in the folder inside turns the deletion on for exactly
// one fixture. TestProduct uses the normal program of the image.
//
// The local tests use the S3 stand-in. README.md has the state of the tests on Bunny
// Storage.
package retention

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/checks/history"
)

// maxSkew is the largest difference between the clock of a request and ours. S3
// services refuse more. It proves that no program uses the clock of the fixture.
const maxSkew = 5 * time.Minute

// Gate is between the backup tool and S3. It permits reads in one repository, and
// the deletion of the selected files. The first other request closes it for ever.
//
// It is the reason why a wrong selection of the product cannot delete a file.
type Gate struct {
	// Host and Zone are what the backup tool knows.
	Host, Zone string
	Fixture    Fixture
	Selection  Selection
	// Upstream gets each permitted request: a stand-in, or the Zone of bunny.net.
	Upstream http.Handler
	// Expire permits the deletion. Without it, the gate only permits reads.
	Expire bool
	// Before sees each deletion before S3. False cuts the connection.
	Before func(request int, keys []string) bool

	mu       sync.Mutex
	requests int
	refused  string
}

// Refused tells why the gate is closed. It is empty for an open gate.
func (g *Gate) Refused() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refused
}

// Deletions is the number of requests to delete.
func (g *Gate) Deletions() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.requests
}

func (g *Gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, history.MaxFile))
	if err != nil {
		return
	}
	deletes, reason := g.look(r, body)
	g.mu.Lock()
	if g.refused == "" {
		g.refused = reason
	}
	closed := g.refused != ""
	if !closed && len(deletes) > 0 {
		g.requests++
	}
	n := g.requests
	g.mu.Unlock()
	if closed {
		http.Error(w, "the gate is closed", http.StatusForbidden)
		return
	}
	if len(deletes) > 0 && g.Before != nil && !g.Before(n, deletes) {
		// This panic is the documented way to cut a connection.
		panic(http.ErrAbortHandler)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	g.Upstream.ServeHTTP(w, r)
}

// look returns the keys that a request deletes, or the reason to refuse it.
func (g *Gate) look(r *http.Request, body []byte) (deletes []string, reason string) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	at, err := time.Parse("20060102T150405Z", r.Header.Get("x-amz-date"))
	zone, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch {
	case host != g.Host || zone != g.Zone:
		return nil, "a request for a different place"
	case err != nil || time.Since(at).Abs() > maxSkew:
		return nil, "a request with a wrong clock"
	}
	q := r.URL.Query()
	root := g.Fixture.Root()
	if key == "" {
		switch {
		case r.Method == http.MethodGet && q.Get("list-type") == "2" && strings.HasPrefix(q.Get("prefix"), root):
			return nil, ""
		case r.Method != http.MethodPost || !q.Has("delete"):
			return nil, fmt.Sprintf("a list of %q, or a change, outside of the repository", q.Get("prefix"))
		}
		var in struct{ Object []struct{ Key string } }
		if xml.Unmarshal(body, &in) != nil || len(in.Object) == 0 {
			return nil, "a deletion that the gate cannot read"
		}
		for _, o := range in.Object {
			deletes = append(deletes, o.Key)
		}
		return deletes, g.deletion(deletes)
	}
	if key == strings.TrimSuffix(root, "/") && r.Method == http.MethodHead {
		// The tool looks for the root before a list.
		return nil, ""
	}
	name, inside := strings.CutPrefix(key, root)
	if !inside || !fs.ValidPath(strings.TrimSuffix(name, "/")) {
		return nil, fmt.Sprintf("the file %q, outside of the repository", key)
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		return nil, ""
	case http.MethodDelete:
		if len(q) == 0 {
			return []string{key}, g.deletion([]string{key})
		}
	case http.MethodPut:
		if g.Expire && len(q) == 0 && r.Header.Get("x-amz-copy-source") == "" {
			for _, info := range g.Selection.Info {
				if name == info {
					return nil, ""
				}
			}
		}
	}
	return nil, "a change of " + name
}

func (g *Gate) deletion(keys []string) (reason string) {
	if !g.Expire {
		return "a deletion without permission"
	}
	for _, key := range keys {
		name, ok := strings.CutPrefix(key, g.Fixture.Root())
		if !ok || !deletes(g.Selection, name) {
			return fmt.Sprintf("the deletion of %q", key)
		}
	}
	return ""
}

// deletes tells if a file is old. The marker of an empty folder is old if each file
// of this folder is old.
func deletes(s Selection, name string) bool {
	old := false
	for _, o := range s.Delete {
		old = old || o.Key == name || strings.HasSuffix(name, "/") && strings.HasPrefix(o.Key, name)
	}
	for _, o := range s.Keep {
		if strings.HasSuffix(name, "/") && strings.HasPrefix(o.Key, name) {
			return false
		}
	}
	return old
}
