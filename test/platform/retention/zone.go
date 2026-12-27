package retention

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/files"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/history"
)

// Zone is the storage zone of one run, behind the gate. Only the run writes to it.
type Zone struct {
	*files.Zone

	mu sync.Mutex
	// there has the uploaded files that nobody asked to delete.
	there   map[string]bool
	trouble []string
}

// Trouble has the requests of the backup tool with an error of the zone or a cut answer. A
// 404 counts only for an uploaded file that nobody asked to delete, because the tool also
// looks for files that can be missing. A wrong list or a wrong content with the status 200
// is not here.
func (z *Zone) Trouble() []string {
	z.mu.Lock()
	defer z.mu.Unlock()
	return slices.Clone(z.trouble)
}

// forget comes before each deletion. After it, a 404 is a correct answer.
func (z *Zone) forget(keys ...string) {
	z.mu.Lock()
	defer z.mu.Unlock()
	for _, key := range keys {
		delete(z.there, key)
	}
}

func (z *Zone) has(key string) bool {
	z.mu.Lock()
	defer z.mu.Unlock()
	return z.there[key]
}

func (z *Zone) note(r *http.Request, what any) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.trouble = append(z.trouble, fmt.Sprintf("%s %s %s: %v", time.Now().UTC().Format(time.TimeOnly), r.Method, r.URL.Path, what))
}

// Host is the only real address.
const Host = base.S3Host

// Bunny connects to the real zone of a run.
func Bunny(name, key string) (*Zone, error) {
	z, err := files.Bunny(name, key)
	return own(name, z, err)
}

// Local connects to a stand-in on this computer.
func Local(address, name, key, region string, ca []byte) (*Zone, error) {
	z, err := files.Local(address, name, key, region, ca)
	return own(name, z, err)
}

// own gives the right to write, but only for a zone that a run made.
func own(name string, z *files.Zone, err error) (*Zone, error) {
	if err != nil {
		return nil, err
	}
	if !zonePattern.MatchString(name) && !runZone.MatchString(name) {
		return nil, errors.New("the zone must have a name of this test")
	}
	z.Write = true
	return &Zone{Zone: z, there: map[string]bool{}}, nil
}

// Upload puts the fixture into the empty zone. From now on, a 404 for one of its files is trouble.
func (z *Zone) Upload(ctx context.Context, f Fixture, content map[string][]byte) error {
	if err := z.Zone.Upload(ctx, f, content); err != nil {
		return err
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	for _, o := range f.Objects {
		z.there[f.Root()+o.Key] = true
	}
	return nil
}

// Remove deletes all files of the run. From now on, a 404 is a correct answer.
func (z *Zone) Remove(ctx context.Context, f Fixture) error {
	z.mu.Lock()
	clear(z.there)
	z.mu.Unlock()
	return z.Zone.Remove(ctx, f)
}

// RemoveBehaviour deletes the files of the behaviour tests in test/s3, like Remove.
func (z *Zone) RemoveBehaviour(ctx context.Context) error {
	return z.Clear(ctx, func(key string, _ int64) bool { return strings.HasPrefix(key, "behaviour/") })
}

// ServeHTTP sends a request that the gate permitted to this zone. The backup tool knows
// only an invented zone and an invented password, so no container has a secret. The
// signature with the real ones starts here.
func (z *Zone) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, history.MaxFile))
	if err != nil {
		return
	}
	_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	header := http.Header{}
	for name, values := range r.Header {
		switch name {
		case "Authorization", "X-Amz-Date", "X-Amz-Content-Sha256", "User-Agent", "Accept-Encoding", "Content-Length", "Connection":
		case "Content-Md5", "Content-Type", "Range":
			header[name] = values
		default:
			// The zone must not get less than the tool sent.
			http.Error(w, "nobody knows the header "+name, http.StatusNotImplemented)
			return
		}
	}
	switch {
	case r.Method == http.MethodDelete:
		z.forget(key)
	case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
		// The gate read this text before.
		var in struct{ Object []struct{ Key string } }
		if xml.Unmarshal(body, &in) == nil {
			for _, o := range in.Object {
				z.forget(o.Key)
			}
		}
	}
	expected := z.has(key)
	answer, err := z.Send(r.Context(), r.Method, key, r.URL.RawQuery, header, body)
	if err != nil {
		if r.Context().Err() == nil { // The tool did not cut the connection.
			z.note(r, errors.Unwrap(err))
		}
		http.Error(w, "the zone does not answer", http.StatusBadGateway)
		return
	}
	defer answer.Body.Close()
	for name, values := range answer.Header {
		if name != "Connection" && name != "Transfer-Encoding" {
			w.Header()[name] = values
		}
	}
	if answer.StatusCode >= 300 && (answer.StatusCode != http.StatusNotFound || expected) {
		z.note(r, answer.StatusCode)
	}
	w.WriteHeader(answer.StatusCode)
	if _, err := io.Copy(w, answer.Body); err != nil {
		if r.Context().Err() == nil {
			z.note(r, err)
		}
		// A short answer must not look complete.
		panic(http.ErrAbortHandler)
	}
}
