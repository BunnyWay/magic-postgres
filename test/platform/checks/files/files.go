// Package files reads and compares all files in one storage zone. It changes a file only if the
// tool permits it.
package files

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
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/history"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// Zone is the storage zone of one run.
type Zone struct {
	base, name, key, region string
	// HTTP sends all requests. Only a test changes it.
	HTTP *http.Client
	// Write is the right to change files. Only the tool decides about it. Without it, the zone
	// refuses each request that is not a read.
	Write bool
	// Grows is true if the image writes to the zone. Then Audit permits new files of the image,
	// but no new file of an old backup.
	Grows bool
}

// Bunny connects to a real zone in this region, with the usual certificates. It can only read.
func Bunny(region base.Place, name, key string) (*Zone, error) {
	if key == "" || region == "" || region.Check() != nil {
		return nil, errors.New("the password or the region of the zone is missing")
	}
	return connect("https://"+region.S3Host(), name, key, region.S3Region(), nil), nil
}

// Local connects to a stand-in on this computer. It can only read.
func Local(address, name, key, region string, ca []byte) (*Zone, error) {
	host, _, err := net.SplitHostPort(address)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		return nil, errors.New("a stand-in must be on this computer")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("the certificate is not readable")
	}
	return connect("https://"+address, name, key, region, pool), nil
}

func connect(address, name, key, region string, ca *x509.CertPool) *Zone {
	client := &http.Client{
		Timeout: time.Minute,
		// Without this, a proxy or a redirect could lead to a different computer. A tool
		// must see each file as it is, so nothing unpacks an answer.
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca}, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Zone{base: address, name: name, key: key, region: region, HTTP: client}
}

// Send signs a request for one file, or for the complete zone without a key.
func (z *Zone) Send(ctx context.Context, method, key, query string, header http.Header, body []byte) (*http.Response, error) {
	if !z.Write && method != http.MethodGet && method != http.MethodHead {
		return nil, errors.New("the tool does not permit a change of the zone")
	}
	r, err := http.NewRequestWithContext(ctx, method, z.base+"/"+z.name+"/"+key+"?"+query, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	r.Header = header
	s3.Sign(r, body, z.name, z.key, z.region)
	return z.HTTP.Do(r)
}

// Do sends a request, and wants this status. The headers are names and values.
func (z *Zone) Do(ctx context.Context, want int, method, key string, q url.Values, body []byte, headers ...string) ([]byte, error) {
	header := http.Header{}
	for i := 0; i < len(headers); i += 2 {
		header.Set(headers[i], headers[i+1])
	}
	answer, err := z.Send(ctx, method, key, q.Encode(), header, body)
	if err != nil {
		return nil, err
	}
	defer answer.Body.Close()
	data, err := io.ReadAll(io.LimitReader(answer.Body, history.MaxFile+1))
	if err == nil && answer.StatusCode != want {
		err = fmt.Errorf("%s %s gives the status %d", method, key, answer.StatusCode)
	}
	return data, err
}

// Read returns one file.
func (z *Zone) Read(ctx context.Context, key string) ([]byte, error) {
	return z.Do(ctx, http.StatusOK, http.MethodGet, key, nil, nil)
}

// Put writes one file.
func (z *Zone) Put(ctx context.Context, key string, data []byte) error {
	_, err := z.Do(ctx, http.StatusOK, http.MethodPut, key, nil, data)
	return err
}

// Delete removes one file.
func (z *Zone) Delete(ctx context.Context, key string) error {
	_, err := z.Do(ctx, http.StatusNoContent, http.MethodDelete, key, nil, nil)
	return err
}

// List returns the sizes of all files of the complete zone, also outside of the
// repository.
func (z *Zone) List(ctx context.Context) (map[string]int64, error) {
	all, err := z.Entries(ctx, "")
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	for key, e := range all {
		sizes[key] = e.Size
	}
	return sizes, nil
}

// Entry is what the list says about one file. A changed file has a different entry.
type Entry struct {
	Size         int64
	LastModified string
	ETag         string
}

// Entries lists all files below the prefix.
func (z *Zone) Entries(ctx context.Context, prefix string) (map[string]Entry, error) {
	files := map[string]Entry{}
	q := url.Values{"list-type": {"2"}}
	if prefix != "" {
		q.Set("prefix", prefix)
	}
	for {
		text, err := z.Do(ctx, http.StatusOK, http.MethodGet, "", q, nil)
		if err != nil {
			return nil, err
		}
		var page struct {
			XMLName               xml.Name `xml:"ListBucketResult"`
			Name                  string
			IsTruncated           *bool
			NextContinuationToken string
			Contents              []struct {
				Key string
				Entry
			}
		}
		if err := xml.Unmarshal(text, &page); err != nil || page.Name != z.name || page.IsTruncated == nil {
			return nil, errors.New("the list of the zone is not readable, or from a different zone")
		}
		for _, o := range page.Contents {
			if _, twice := files[o.Key]; twice {
				return nil, errors.New("the list of the zone has a file two times")
			}
			if !strings.HasPrefix(o.Key, prefix) {
				return nil, errors.New("the list of the zone has a file of a different place")
			}
			files[o.Key] = o.Entry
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
		_, err := z.List(ctx)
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
func (z *Zone) Upload(ctx context.Context, f history.Fixture, content map[string][]byte) error {
	found, err := z.List(ctx)
	if err != nil {
		return err
	}
	if len(found) > 0 {
		return fmt.Errorf("the zone is not empty: it has %d files", len(found))
	}
	for _, o := range f.Objects {
		data, ok := content[o.Key]
		if !ok || history.NewObject(o.Key, data) != o {
			return fmt.Errorf("the content of %s is different", o.Key)
		}
		if _, err := z.Do(ctx, http.StatusOK, http.MethodPut, f.Root()+o.Key, nil, data, "If-None-Match", "*"); err != nil {
			return err
		}
	}
	_, err = z.Audit(ctx, f, history.Selection{Keep: f.Objects}, false)
	return err
}

// Audit compares the complete zone with the selection. Each file that stays must have
// exactly its old content. An old file is either gone or not changed. It returns the
// number of old files that are still there, and with done, one is an error.
func (z *Zone) Audit(ctx context.Context, f history.Fixture, s history.Selection, done bool) (left int, err error) {
	found, err := z.List(ctx)
	if err != nil {
		return 0, err
	}
	same := func(o history.Object) error {
		data, err := z.Read(ctx, f.Root()+o.Key)
		if err == nil && history.NewObject(o.Key, data) != o {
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
		if z.Grows && s.Permits(f, key) {
			continue
		}
		// Bunny S3 also lists the names of folders, with files and without.
		if !strings.HasSuffix(key, "/") || !f.Made(key, size) {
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
func (z *Zone) Remove(ctx context.Context, f history.Fixture) error { return z.Clear(ctx, f.Made) }

// Clear does the same for the files that made knows.
func (z *Zone) Clear(ctx context.Context, made func(key string, size int64) bool) error {
	for range 12 {
		found, err := z.List(ctx)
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
		for _, key := range keys {
			if err := z.Delete(ctx, key); err != nil {
				return fmt.Errorf("NOT REMOVED: %w", err)
			}
		}
	}
	return errors.New("NOT REMOVED: the zone does not get empty")
}
