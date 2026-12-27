package recoveryguard

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// This is the only file of the package that uses the network itself. It can only read.

// S3Client sends one request.
type S3Client interface {
	Do(*http.Request) (*http.Response, error)
}

// list returns the size, the time, and the sum of each file below the prefix. It only
// reads. The request has a signature, and not the key.
func (d *Driver) list(ctx context.Context, prefix string) (map[string]string, error) {
	client := d.S3
	if client == nil {
		// Without this, a redirect could lead to a different computer.
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	ctx, cancel := context.WithTimeout(ctx, d.Time.Call)
	defer cancel()
	zone, files := d.source.book.Zone.Name, map[string]string{}
	for q := (url.Values{"list-type": {"2"}, "prefix": {prefix}}); ; {
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+d.endpoint+"/"+zone+"/?"+q.Encode(), nil)
		if err != nil {
			return nil, platform.Plain("S3: the address is not correct")
		}
		s3.Sign(r, nil, zone, d.key, d.source.book.Zone.Region.S3Region())
		answer, err := client.Do(r)
		if err != nil {
			return nil, platform.Plain("S3: no answer")
		}
		text, err := io.ReadAll(io.LimitReader(answer.Body, 8<<20))
		answer.Body.Close()
		var page struct {
			XMLName               xml.Name `xml:"ListBucketResult"`
			IsTruncated           *bool
			NextContinuationToken string
			Contents              []struct{ Key, Size, LastModified, ETag string }
		}
		if err != nil || answer.StatusCode != http.StatusOK || xml.Unmarshal(text, &page) != nil || page.IsTruncated == nil {
			return nil, platform.Plain(fmt.Sprintf("S3: the list is not readable. The status is %d", answer.StatusCode))
		}
		for _, o := range page.Contents {
			if !strings.HasPrefix(o.Key, prefix) || files[o.Key] != "" {
				return nil, platform.Plain("S3: the list has a file two times, or a file of a different place")
			}
			files[o.Key] = o.Size + " " + o.LastModified + " " + o.ETag
		}
		if !*page.IsTruncated {
			return files, nil
		}
		if page.NextContinuationToken == "" || page.NextContinuationToken == q.Get("continuation-token") {
			return nil, platform.Plain("S3: the list does not end")
		}
		q.Set("continuation-token", page.NextContinuationToken)
	}
}

// first returns the first bytes of one file. It only reads.
func (d *Driver) first(ctx context.Context, key string, size int) (string, error) {
	client := d.S3
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	ctx, cancel := context.WithTimeout(ctx, d.Time.Call)
	defer cancel()
	zone := d.source.book.Zone.Name
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+d.endpoint+"/"+zone+"/"+key, nil)
	if err != nil {
		return "", platform.Plain("S3: the address is not correct")
	}
	s3.Sign(r, nil, zone, d.key, d.source.book.Zone.Region.S3Region())
	answer, err := client.Do(r)
	if err != nil {
		return "", platform.Plain("S3: no answer")
	}
	defer answer.Body.Close()
	text := make([]byte, size)
	if _, err := io.ReadFull(answer.Body, text); err != nil || answer.StatusCode != http.StatusOK {
		return "", platform.Plain(fmt.Sprintf("S3: the file is not readable. The status is %d", answer.StatusCode))
	}
	return string(text), nil
}
