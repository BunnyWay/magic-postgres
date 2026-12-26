package s3

import (
	"bytes"
	"crypto/md5"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The tests in this file describe how Bunny S3 behaves. They run against the
// stand-in. With these variables, they run against a real zone instead:
//
//	BUNNY_S3_ENDPOINT, BUNNY_S3_ZONE, BUNNY_S3_KEY
//
// The region of the signature is the first part of the endpoint name.

type client struct {
	t                       *testing.T
	base, zone, key, region string
	folder                  string // every key of one test starts with this
	http                    *http.Client
}

// connect returns a client for the real zone or for a new stand-in.
func connect(t *testing.T) *client {
	c := &client{t: t, folder: fmt.Sprintf("behaviour/%s-%d/", t.Name(), time.Now().UnixNano())}
	if endpoint := os.Getenv("BUNNY_S3_ENDPOINT"); endpoint != "" {
		c.base, c.zone, c.key = "https://"+endpoint, os.Getenv("BUNNY_S3_ZONE"), os.Getenv("BUNNY_S3_KEY")
		c.region, _, _ = strings.Cut(endpoint, "-")
		c.http = &http.Client{Timeout: time.Minute}
		return c
	}
	_, c2 := standIn(t)
	c.base, c.zone, c.key, c.region, c.http = c2.base, c2.zone, c2.key, c2.region, c2.http
	return c
}

func standIn(t *testing.T) (*Server, *client) {
	s, err := Start("test-zone", "main-key", "read-only-key")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(s.CA)
	return s, &client{
		t: t, base: fmt.Sprintf("https://localhost:%d", s.Port), zone: s.Zone, key: "main-key", region: Region,
		http: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}},
	}
}

func (c *client) try(method, key, query string, body []byte, headers ...string) (int, []byte, error) {
	u := c.base + "/" + c.zone + "/" + escape(key, true)
	if query != "" {
		u += "?" + query
	}
	r, err := http.NewRequest(method, u, bytes.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	Sign(r, body, c.zone, c.key, c.region)
	answer, err := c.http.Do(r)
	if err != nil {
		return 0, nil, err
	}
	defer answer.Body.Close()
	data, err := io.ReadAll(answer.Body)
	return answer.StatusCode, data, err
}

func (c *client) do(want int, method, key, query string, body []byte, headers ...string) []byte {
	c.t.Helper()
	status, data, err := c.try(method, key, query, body, headers...)
	if err != nil {
		c.t.Fatalf("%s %s?%s: %v", method, key, query, err)
	}
	if status != want {
		c.t.Fatalf("%s %s?%s: got %d, want %d\n%s", method, key, query, status, want, data)
	}
	return data
}

// list returns all keys and folders under a prefix, over all pages.
func (c *client) list(prefix, delimiter string, page int) (keys, folders []string) {
	c.t.Helper()
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}, "max-keys": {fmt.Sprint(page)}}
		if delimiter != "" {
			q.Set("delimiter", delimiter)
		}
		if token != "" {
			q.Set("continuation-token", token)
		}
		var out listResult
		if err := xml.Unmarshal(c.do(200, "GET", "", query(q), nil), &out); err != nil {
			c.t.Fatal(err)
		}
		for _, e := range out.Contents {
			keys = append(keys, e.Key)
		}
		for _, p := range out.CommonPrefixes {
			folders = append(folders, p.Prefix)
		}
		if token = out.NextContinuationToken; !out.IsTruncated {
			return keys, folders
		}
	}
}

func TestWriteReadDelete(t *testing.T) {
	c := connect(t)
	key := c.folder + "a file+ä.txt"
	c.do(404, "GET", key, "", nil)
	c.do(200, "PUT", key, "", []byte("0123456789"))
	if got := c.do(200, "GET", key, "", nil); string(got) != "0123456789" {
		t.Fatalf("got %q", got)
	}
	if got := c.do(206, "GET", key, "", nil, "Range", "bytes=2-4"); string(got) != "234" {
		t.Fatalf("range: got %q", got)
	}
	c.do(200, "HEAD", key, "", nil)
	c.do(200, "PUT", key, "", []byte("new"))
	if got := c.do(200, "GET", key, "", nil); string(got) != "new" {
		t.Fatalf("overwrite: got %q", got)
	}
	c.do(204, "DELETE", key, "", nil)
	c.do(404, "GET", key, "", nil)
}

func TestDamagedUploadIsRefused(t *testing.T) {
	c := connect(t)
	sum := md5.Sum([]byte("other"))
	c.do(400, "PUT", c.folder+"x", "", []byte("data"), "Content-MD5", base64.StdEncoding.EncodeToString(sum[:]))
	c.do(404, "GET", c.folder+"x", "", nil)
}

func TestList(t *testing.T) {
	c := connect(t)
	for _, name := range []string{"a", "b/1", "b/2", "c/d/1", "e"} {
		c.do(200, "PUT", c.folder+name, "", []byte("x"))
	}
	for _, page := range []int{1, 2, 1000} {
		keys, _ := c.list(c.folder, "", page)
		if !slices.Contains(keys, c.folder+"b/") {
			t.Errorf("page size %d: no marker of a folder with files: %v", page, keys)
		}
		if slices.Contains(keys, c.folder) {
			t.Errorf("page size %d: a marker of the prefix itself: %v", page, keys)
		}
		keys = slices.DeleteFunc(keys, func(k string) bool { return strings.HasSuffix(k, "/") })
		if len(keys) != 5 {
			t.Errorf("page size %d: keys %v", page, keys)
		}
		keys, folders := c.list(c.folder, "/", page)
		if !slices.Equal(keys, []string{c.folder + "a", c.folder + "e"}) ||
			!slices.Equal(folders, []string{c.folder + "b/", c.folder + "c/"}) {
			t.Errorf("page size %d: keys %v, folders %v", page, keys, folders)
		}
	}
}

// TestListAnswer reads the form of Bunny S3, and the one of Amazon S3. The first
// text is not a raw record. It has what the live runs of test/platform/retention
// found: no namespace, and the marker of a folder with files.
func TestListAnswer(t *testing.T) {
	const bunny = `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult><Name>zone</Name><IsTruncated>false</IsTruncated><Contents><Key>a/</Key><Size>0</Size></Contents><Contents><Key>a/1</Key><Size>3</Size></Contents></ListBucketResult>`
	amazon := strings.Replace(bunny, "<ListBucketResult>", `<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`, 1)
	for name, text := range map[string]string{"bunny": bunny, "amazon": amazon} {
		var out listResult
		if err := xml.Unmarshal([]byte(text), &out); err != nil {
			t.Errorf("%s: %v", name, err)
		} else if out.Name != "zone" || !slices.Equal(out.Contents, []listEntry{{Key: "a/"}, {Key: "a/1", Size: 3}}) {
			t.Errorf("%s: %+v", name, out)
		}
	}
	_, c := standIn(t)
	if got := c.do(200, "GET", "", "list-type=2", nil); !bytes.Contains(got, []byte("<ListBucketResult><Name>")) {
		t.Errorf("the stand-in sends %s", got)
	}
}

func TestEmptyFolderStays(t *testing.T) {
	c := connect(t)
	c.do(200, "PUT", c.folder+"old/1", "", []byte("x"))
	c.do(204, "DELETE", c.folder+"old/1", "", nil)
	if keys, _ := c.list(c.folder, "", 1000); !slices.Equal(keys, []string{c.folder + "old/"}) {
		t.Errorf("keys %v", keys)
	}
	if keys, folders := c.list(c.folder, "/", 1000); len(keys) > 0 || !slices.Equal(folders, []string{c.folder + "old/"}) {
		t.Errorf("with a delimiter: keys %v, folders %v", keys, folders)
	}
	for _, delimiter := range []string{"", "/"} {
		if keys, folders := c.list(c.folder+"old/", delimiter, 1000); len(keys)+len(folders) > 0 {
			t.Errorf("a marker of the prefix itself: %v %v", keys, folders)
		}
	}
}

func TestDeleteMany(t *testing.T) {
	c := connect(t)
	c.do(200, "PUT", c.folder+"1", "", []byte("x"))
	c.do(200, "PUT", c.folder+"2", "", []byte("x"))
	body := []byte("<Delete><Object><Key>" + c.folder + "1</Key></Object><Object><Key>" + c.folder + "missing</Key></Object></Delete>")
	c.do(400, "POST", "", "delete=", body)
	sum := md5.Sum(body)
	c.do(200, "POST", "", "delete=", body, "Content-MD5", base64.StdEncoding.EncodeToString(sum[:]))
	c.do(404, "GET", c.folder+"1", "", nil)
	c.do(200, "GET", c.folder+"2", "", nil)
}

func TestUploadInParts(t *testing.T) {
	c := connect(t)
	key := c.folder + "large"
	var started struct{ UploadId string }
	if err := xml.Unmarshal(c.do(200, "POST", key, "uploads=", nil), &started); err != nil {
		t.Fatal(err)
	}
	parts := [][]byte{bytes.Repeat([]byte("a"), 5<<20), []byte("end")}
	complete := "<CompleteMultipartUpload>"
	for i, part := range parts {
		c.do(200, "PUT", key, fmt.Sprintf("partNumber=%d&uploadId=%s", i+1, escape(started.UploadId, false)), part)
		complete += fmt.Sprintf(`<Part><PartNumber>%d</PartNumber><ETag>"%x"</ETag></Part>`, i+1, md5.Sum(part))
	}
	c.do(404, "GET", key, "", nil)
	c.do(200, "POST", key, "uploadId="+escape(started.UploadId, false), []byte(complete+"</CompleteMultipartUpload>"))
	if got := c.do(200, "GET", key, "", nil); !bytes.Equal(got, bytes.Join(parts, nil)) {
		t.Fatalf("got %d bytes", len(got))
	}
}

// TestConditionalWriteIsNoLock shows why the image cannot use a conditional
// write to find one owner.
func TestConditionalWriteIsNoLock(t *testing.T) {
	c := connect(t)
	c.do(200, "PUT", c.folder+"late", "", []byte("first"), "If-None-Match", "*")
	c.do(412, "PUT", c.folder+"late", "", []byte("second"), "If-None-Match", "*")

	// On Bunny S3, 5 of 31 races had only one winner. So one such race proves
	// nothing, but 10 in sequence are no accident.
	const races = 10
	for race := range races {
		var wg sync.WaitGroup
		var winners atomic.Int32
		for i := range 12 {
			wg.Go(func() {
				status, _, err := c.try("PUT", fmt.Sprintf("%stogether-%d", c.folder, race), "", []byte(fmt.Sprint(i)), "If-None-Match", "*")
				if err == nil && status == 200 {
					winners.Add(1)
				}
			})
		}
		wg.Wait()
		if winners.Load() >= 2 {
			return
		}
	}
	t.Fatalf("no race of %d had two winners. Is a conditional write a lock now?", races)
}

func TestWrongKey(t *testing.T) {
	c := connect(t)
	c.key = "wrong"
	if got := c.do(403, "GET", c.folder+"x", "", nil); !bytes.Contains(got, []byte("SignatureDoesNotMatch")) {
		t.Fatalf("got %s", got)
	}
}
