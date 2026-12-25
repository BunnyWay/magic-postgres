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
	"time"

	"github.com/BunnyWay/magic-postgres/test/s3"
)

// Zone is the storage zone of one run. Only the run writes to it.
type Zone struct {
	base, name, key, region string
	http                    *http.Client
}

// Local connects to a stand-in on this computer. There is no function for a different
// address: see Missing.
func Local(address, name, key, region string, ca []byte) (*Zone, error) {
	host, _, err := net.SplitHostPort(address)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		return nil, errors.New("this version works only with a stand-in on this computer")
	}
	if !zonePattern.MatchString(name) {
		return nil, errors.New("the zone must have a name of this test")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("the certificate is not readable")
	}
	client := &http.Client{
		Timeout: time.Minute,
		// Without this, a proxy or a redirect could lead to a different computer.
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Zone{"https://" + address, name, key, region, client}, nil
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
	}
	_, err = z.Audit(ctx, f, Selection{Keep: f.Objects}, false)
	return err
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
	for _, o := range s.Keep {
		if _, ok := found[f.Root()+o.Key]; !ok {
			return 0, fmt.Errorf("%s is gone, but it must stay", o.Key)
		}
		if err := same(o); err != nil {
			return 0, err
		}
		delete(found, f.Root()+o.Key)
	}
	for _, name := range s.Info {
		if found[f.Root()+name] == 0 {
			return 0, fmt.Errorf("%s is gone, but it must stay", name)
		}
		delete(found, f.Root()+name)
	}
	for _, o := range s.Delete {
		if _, ok := found[f.Root()+o.Key]; !ok {
			continue
		}
		left++
		if err := same(o); err != nil {
			return left, err
		}
		delete(found, f.Root()+o.Key)
	}
	for key, size := range found {
		// Bunny S3 keeps the name of an empty folder.
		name, ok := strings.CutPrefix(key, f.Root())
		if !ok || size != 0 || !strings.HasSuffix(name, "/") || !s.deletes(name) {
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
func (z *Zone) Remove(ctx context.Context, f Fixture) error {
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
			if !f.made(key, size) {
				return fmt.Errorf("NOT REMOVED: the run did not make %q", key)
			}
			keys = append(keys, key)
		}
		slices.Sort(keys)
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
