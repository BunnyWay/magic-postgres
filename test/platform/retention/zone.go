package retention

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/BunnyWay/magic-postgres/test/s3"
)

// Zone is the storage zone of one run. Only the run writes to it.
type Zone struct {
	base, name, key, region string
	http                    *http.Client
	// Grows is true if the image writes to the zone. Then Audit permits new files of the image,
	// but no new file of an old backup.
	Grows bool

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

// Host is the only real address, and bunnyRegion is its name in a signature.
const Host, bunnyRegion = "de-s3.storage.bunnycdn.com", "de"

// Bunny connects to the real zone of a run, with the usual certificates.
func Bunny(name, key string) (*Zone, error) {
	if key == "" {
		return nil, errors.New("the password of the zone is missing")
	}
	return connect("https://"+Host, name, key, bunnyRegion, nil)
}

// Local connects to a stand-in on this computer.
func Local(address, name, key, region string, ca []byte) (*Zone, error) {
	host, _, err := net.SplitHostPort(address)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		return nil, errors.New("a stand-in must be on this computer")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("the certificate is not readable")
	}
	return connect("https://"+address, name, key, region, pool)
}

func connect(base, name, key, region string, ca *x509.CertPool) (*Zone, error) {
	if !zonePattern.MatchString(name) && !runZone.MatchString(name) {
		return nil, errors.New("the zone must have a name of this test")
	}
	client := &http.Client{
		Timeout: time.Minute,
		// Without this, a proxy or a redirect could lead to a different computer. The gate
		// must see each file as it is, so nothing unpacks an answer.
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca}, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Zone{base: base, name: name, key: key, region: region, http: client, there: map[string]bool{}}, nil
}

// ServeHTTP sends a request that the gate permitted to this zone. The backup tool knows
// only an invented zone and an invented password, so no container has a secret. The
// signature with the real ones starts here.
func (z *Zone) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxFile))
	if err != nil {
		return
	}
	_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	out, err := http.NewRequestWithContext(r.Context(), r.Method, z.base+"/"+z.name+"/"+key+"?"+r.URL.RawQuery, bytes.NewReader(body))
	if err != nil {
		http.Error(w, "the request is not correct", http.StatusBadRequest)
		return
	}
	for name, values := range r.Header {
		switch name {
		case "Authorization", "X-Amz-Date", "X-Amz-Content-Sha256", "User-Agent", "Accept-Encoding", "Content-Length", "Connection":
		case "Content-Md5", "Content-Type", "Range":
			out.Header[name] = values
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
	s3.Sign(out, body, z.name, z.key, z.region)
	answer, err := z.http.Do(out)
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

func (z *Zone) do(ctx context.Context, want int, method, key string, q url.Values, body []byte, headers ...string) ([]byte, error) {
	r, err := http.NewRequestWithContext(ctx, method, z.base+"/"+z.name+"/"+key+"?"+q.Encode(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	s3.Sign(r, body, z.name, z.key, z.region)
	answer, err := z.http.Do(r)
	if err != nil {
		return nil, err
	}
	defer answer.Body.Close()
	data, err := io.ReadAll(io.LimitReader(answer.Body, maxFile+1))
	if err == nil && answer.StatusCode != want {
		err = fmt.Errorf("%s %s gives the status %d", method, key, answer.StatusCode)
	}
	return data, err
}

// list returns the sizes of all files of the complete zone, also outside of the
// repository.
func (z *Zone) list(ctx context.Context) (map[string]int64, error) {
	files := map[string]int64{}
	for q := (url.Values{"list-type": {"2"}}); ; {
		text, err := z.do(ctx, http.StatusOK, http.MethodGet, "", q, nil)
		if err != nil {
			return nil, err
		}
		var page struct {
			XMLName               xml.Name `xml:"ListBucketResult"`
			Name                  string
			IsTruncated           *bool
			NextContinuationToken string
			Contents              []struct {
				Key  string
				Size int64
			}
		}
		if err := xml.Unmarshal(text, &page); err != nil || page.Name != z.name || page.IsTruncated == nil {
			return nil, errors.New("the list of the zone is not readable, or from a different zone")
		}
		for _, o := range page.Contents {
			if _, twice := files[o.Key]; twice {
				return nil, errors.New("the list of the zone has a file two times")
			}
			files[o.Key] = o.Size
		}
		if !*page.IsTruncated {
			return files, nil
		}
		if page.NextContinuationToken == "" || page.NextContinuationToken == q.Get("continuation-token") {
			return nil, errors.New("the list of the zone does not end")
		}
		q.Set("continuation-token", page.NextContinuationToken)
	}
}

// Ready waits for a new zone, and returns how long that took. For some seconds, S3 says
// that a new zone does not exist. One good answer is not enough, because S3 has several
// servers.
func (z *Zone) Ready(ctx context.Context, limit, pause time.Duration) (time.Duration, error) {
	began := time.Now()
	for good := 0; ; {
		_, err := z.list(ctx)
		if good++; err != nil {
			good = 0
		}
		if good == 10 {
			return time.Since(began), nil
		}
		if time.Since(began) > limit {
			return 0, fmt.Errorf("the new zone does not work: %w", err)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(pause):
		}
	}
}

// Upload puts the fixture into a zone that has nothing, and reads all of it back.
func (z *Zone) Upload(ctx context.Context, f Fixture, content map[string][]byte) error {
	found, err := z.list(ctx)
	if err != nil {
		return err
	}
	if len(found) > 0 {
		return fmt.Errorf("the zone is not empty: it has %d files", len(found))
	}
	for _, o := range f.Objects {
		data, ok := content[o.Key]
		if !ok || object(o.Key, data) != o {
			return fmt.Errorf("the content of %s is different", o.Key)
		}
		if _, err := z.do(ctx, http.StatusOK, http.MethodPut, f.Root()+o.Key, nil, data, "If-None-Match", "*"); err != nil {
			return err
		}
		z.mu.Lock()
		z.there[f.Root()+o.Key] = true
		z.mu.Unlock()
	}
	_, err = z.Audit(ctx, f, Selection{Keep: f.Objects}, false)
	return err
}

// VolumeKey is the volume of the database. It is in the zone only until the app has it.
const VolumeKey = "volume.tgz"

// SendVolume lends the volume to the zone.
func (z *Zone) SendVolume(ctx context.Context, data []byte) error {
	_, err := z.do(ctx, http.StatusOK, http.MethodPut, VolumeKey, nil, data)
	return err
}

// RemoveVolume removes it again.
func (z *Zone) RemoveVolume(ctx context.Context) error {
	_, err := z.do(ctx, http.StatusNoContent, http.MethodDelete, VolumeKey, nil, nil)
	return err
}

// permits tells if the image can write this new file. An old backup or an old change file must
// not come back.
func (s Selection) permits(f Fixture, key string) bool {
	name, ok := strings.CutPrefix(key, f.Root())
	if !ok {
		return strings.HasPrefix(key, strings.TrimSuffix(f.Root(), "repo/"))
	}
	if m := walFile.FindStringSubmatch(strings.TrimPrefix(name, archive)); m != nil && m[1] < s.Base.First {
		return false
	}
	return !slices.ContainsFunc(s.Old, func(label string) bool { return strings.HasPrefix(name, backups+label+"/") })
}

// Audit compares the complete zone with the selection. Each file that stays must have
// exactly its old content. An old file is either gone or not changed. It returns the
// number of old files that are still there, and with done, one is an error.
func (z *Zone) Audit(ctx context.Context, f Fixture, s Selection, done bool) (left int, err error) {
	found, err := z.list(ctx)
	if err != nil {
		return 0, err
	}
	same := func(o Object) error {
		data, err := z.do(ctx, http.StatusOK, http.MethodGet, f.Root()+o.Key, nil, nil)
		if err == nil && object(o.Key, data) != o {
			err = fmt.Errorf("%s has a different content", o.Key)
		}
		return err
	}
	for _, o := range s.Delete {
		if _, ok := found[f.Root()+o.Key]; ok {
			left++
		}
	}
	for _, o := range s.Keep {
		if _, ok := found[f.Root()+o.Key]; !ok {
			return left, fmt.Errorf("%s is gone, but it must stay", o.Key)
		}
		if err := same(o); err != nil {
			return left, err
		}
		delete(found, f.Root()+o.Key)
	}
	for _, name := range s.Info {
		if found[f.Root()+name] == 0 {
			return left, fmt.Errorf("%s is gone, but it must stay", name)
		}
		delete(found, f.Root()+name)
	}
	for _, o := range s.Delete {
		if _, ok := found[f.Root()+o.Key]; !ok {
			continue
		}
		if err := same(o); err != nil {
			return left, err
		}
		delete(found, f.Root()+o.Key)
	}
	for key, size := range found {
		if z.Grows && s.permits(f, key) {
			continue
		}
		// Bunny S3 also lists the names of folders, with files and without.
		if !strings.HasSuffix(key, "/") || !f.made(key, size) {
			return left, fmt.Errorf("nobody knows the file %q", key)
		}
	}
	if done && left > 0 {
		return left, fmt.Errorf("%d old files are still there", left)
	}
	return left, nil
}

// Remove deletes all files of the run, and reads the empty zone back. If there is one
// file that the run did not make, it deletes nothing.
func (z *Zone) Remove(ctx context.Context, f Fixture) error { return z.clear(ctx, f.made) }

// RemoveBehaviour does the same for the files of the behaviour tests in test/s3.
func (z *Zone) RemoveBehaviour(ctx context.Context) error {
	return z.clear(ctx, func(key string, _ int64) bool { return strings.HasPrefix(key, "behaviour/") })
}

func (z *Zone) clear(ctx context.Context, made func(key string, size int64) bool) error {
	for range 12 {
		found, err := z.list(ctx)
		if err != nil {
			return err
		}
		if len(found) == 0 {
			return nil
		}
		var keys []string
		for key, size := range found {
			if !made(key, size) {
				return fmt.Errorf("NOT REMOVED: the run did not make %q", key)
			}
			keys = append(keys, key)
		}
		slices.Sort(keys)
		z.forget(keys...)
		for _, key := range keys {
			if _, err := z.do(ctx, http.StatusNoContent, http.MethodDelete, key, nil, nil); err != nil {
				return fmt.Errorf("NOT REMOVED: %w", err)
			}
		}
	}
	return errors.New("NOT REMOVED: the zone does not get empty")
}

// made tells if a file is from the fixture, or the marker of one of its folders.
func (f Fixture) made(key string, size int64) bool {
	return slices.ContainsFunc(f.Objects, func(o Object) bool {
		full := f.Root() + o.Key
		return key == full || size == 0 && strings.HasSuffix(key, "/") && strings.HasPrefix(full, key)
	})
}
