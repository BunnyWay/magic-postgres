package ownership

import (
	"cmp"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	testZone   = "double-zone"
	testKey    = "double-secret-key"
	testRegion = "de"
)

// double is a local S3 server. Its zero behaviour is strict: each condition
// and its write are one step. The fields add one defect each.
type double struct {
	url string

	// gate holds conditional writes to a "race" key until this many arrive.
	gate int
	// racy checks the condition before the gate, and writes after it.
	racy bool
	// noIfMatch answers 501 to If-Match. ignore* drops the condition.
	noIfMatch, ignoreIfMatch, ignoreIfNoneMatch bool
	// intercept can answer a request itself. commit stores the body.
	intercept func(w http.ResponseWriter, r *http.Request, key string, commit func()) bool
	// seen changes what a GET finds.
	seen func(key string, versions [][]byte) [][]byte
	// readETag and readBody replace a part of the answer to each GET.
	readETag, readBody string
	// page changes a LIST answer.
	page func(*doublePage)

	mu       sync.Mutex
	versions map[string][][]byte
	waiting  map[string]*rendezvous
	requests []string
}

type rendezvous struct {
	count int
	open  chan struct{}
}

type doublePage struct {
	XMLName               xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListBucketResult"`
	IsTruncated           string   `xml:",omitempty"`
	NextContinuationToken string   `xml:",omitempty"`
	Contents              []doubleEntry
}

type doubleEntry struct{ Key string }

func startDouble(t *testing.T, d *double) *double {
	t.Helper()
	d.versions, d.waiting = map[string][][]byte{}, map[string]*rendezvous{}
	server := httptest.NewServer(d)
	t.Cleanup(server.Close)
	d.url = server.URL
	return d
}

func (d *double) config() Config {
	return Config{Endpoint: d.url, Region: testRegion, Zone: testZone, Key: NewSecret(testKey)}
}

func (d *double) client(t *testing.T) *Client {
	t.Helper()
	c, err := NewClient(d.config())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (d *double) write(key string, body []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.versions[key] = append(d.versions[key], body)
}

func (d *double) keys() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var keys []string
	for key := range d.versions {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// log returns the requests that start with a method.
func (d *double) log(method string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, r := range d.requests {
		if strings.HasPrefix(r, method) {
			out = append(out, r)
		}
	}
	return out
}

func etag(body []byte) string { return fmt.Sprintf(`"%x"`, md5.Sum(body)) }

func (d *double) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	zone, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	d.mu.Lock()
	d.requests = append(d.requests, r.Method+" "+key)
	d.mu.Unlock()
	if zone != testZone || !signed(r, body) {
		refuse(w, 403, "SignatureDoesNotMatch")
		return
	}
	if d.intercept != nil && d.intercept(w, r, key, func() { d.write(key, body) }) {
		return
	}
	switch {
	case r.Method == "PUT" && key != "":
		d.put(w, r, key, body)
	case r.Method == "GET" && key != "":
		d.get(w, key)
	case r.Method == "GET" && r.URL.Query().Get("list-type") == "2":
		d.list(w, r.URL.Query())
	case r.Method == "DELETE" && key != "":
		d.mu.Lock()
		delete(d.versions, key)
		d.mu.Unlock()
		w.WriteHeader(204)
	default:
		refuse(w, 501, "NotImplemented")
	}
}

func (d *double) put(w http.ResponseWriter, r *http.Request, key string, body []byte) {
	none, match := r.Header.Get("If-None-Match"), r.Header.Get("If-Match")
	if match != "" && d.noIfMatch {
		refuse(w, 501, "NotImplemented")
		return
	}
	// The caller holds the lock.
	allowed := func() bool {
		stored := d.versions[key]
		if none == "*" && !d.ignoreIfNoneMatch && stored != nil {
			return false
		}
		if match != "" && !d.ignoreIfMatch && (stored == nil || etag(stored[len(stored)-1]) != match) {
			return false
		}
		return true
	}
	early := true
	if d.racy {
		d.mu.Lock()
		early = allowed()
		d.mu.Unlock()
	}
	if d.gate > 0 && none+match != "" && strings.Contains(key, "race") && !d.meet(r, key) {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !early || (!d.racy && !allowed()) {
		refuse(w, 412, "PreconditionFailed")
		return
	}
	d.versions[key] = append(d.versions[key], body)
	w.Header().Set("ETag", etag(body))
}

// meet waits until all racers arrive, or until this client leaves.
func (d *double) meet(r *http.Request, key string) bool {
	d.mu.Lock()
	m := d.waiting[key]
	if m == nil {
		m = &rendezvous{open: make(chan struct{})}
		d.waiting[key] = m
	}
	if m.count++; m.count == d.gate {
		close(m.open)
	}
	d.mu.Unlock()
	select {
	case <-m.open:
		return true
	case <-r.Context().Done():
		return false
	}
}

func (d *double) get(w http.ResponseWriter, key string) {
	d.mu.Lock()
	versions := slices.Clone(d.versions[key])
	d.mu.Unlock()
	if d.seen != nil {
		versions = d.seen(key, versions)
	}
	if len(versions) == 0 {
		refuse(w, 404, "NoSuchKey")
		return
	}
	body := versions[len(versions)-1]
	w.Header().Set("ETag", cmp.Or(d.readETag, etag(body)))
	io.WriteString(w, cmp.Or(d.readBody, string(body)))
}

func (d *double) list(w http.ResponseWriter, q url.Values) {
	limit, _ := strconv.Atoi(q.Get("max-keys"))
	out := doublePage{IsTruncated: "false"}
	for _, key := range d.keys() {
		if !strings.HasPrefix(key, q.Get("prefix")) || key <= q.Get("continuation-token") {
			continue
		}
		if len(out.Contents) == limit {
			out.IsTruncated, out.NextContinuationToken = "true", out.Contents[limit-1].Key
			break
		}
		out.Contents = append(out.Contents, doubleEntry{key})
	}
	if d.page != nil {
		d.page(&out)
	}
	text, _ := xml.Marshal(out)
	w.Write(text)
}

func refuse(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, "<Error><Code>%s</Code><Message>double</Message></Error>", code)
}

// signed checks a version 4 signature. It shares no code with the signer.
func signed(r *http.Request, body []byte) bool {
	fields := map[string]string{}
	rest, ok := strings.CutPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ")
	for part := range strings.SplitSeq(rest, ", ") {
		name, value, _ := strings.Cut(part, "=")
		fields[name] = value
	}
	names := strings.Split(fields["SignedHeaders"], ";")
	for _, name := range []string{"host", "x-amz-date", "x-amz-content-sha256"} {
		ok = ok && slices.Contains(names, name)
	}
	// A condition without a signature could change on its way.
	for _, name := range []string{"if-match", "if-none-match"} {
		ok = ok && (r.Header.Get(name) == "" || slices.Contains(names, name))
	}
	access, scope, _ := strings.Cut(fields["Credential"], "/")
	hash := fmt.Sprintf("%x", sha256.Sum256(body))
	return ok && access == testZone && hash == r.Header.Get("x-amz-content-sha256") &&
		hmac.Equal([]byte(fields["Signature"]), []byte(expected(r, names, scope, testKey)))
}

func expected(r *http.Request, names []string, scope, secret string) string {
	var canonical strings.Builder
	query := strings.ReplaceAll(r.URL.Query().Encode(), "+", "%20")
	fmt.Fprintf(&canonical, "%s\n%s\n%s\n", r.Method, r.URL.EscapedPath(), query)
	for _, name := range names {
		value := r.Header.Get(name)
		if name == "host" {
			value = r.Host
		}
		fmt.Fprintf(&canonical, "%s:%s\n", name, strings.TrimSpace(value))
	}
	fmt.Fprintf(&canonical, "\n%s\n%s", strings.Join(names, ";"), r.Header.Get("x-amz-content-sha256"))
	mac := func(key []byte, text string) []byte {
		h := hmac.New(sha256.New, key)
		io.WriteString(h, text)
		return h.Sum(nil)
	}
	key := []byte("AWS4" + secret)
	for part := range strings.SplitSeq(scope, "/") {
		key = mac(key, part)
	}
	return hex.EncodeToString(mac(key, fmt.Sprintf("AWS4-HMAC-SHA256\n%s\n%s\n%x",
		r.Header.Get("x-amz-date"), scope, sha256.Sum256([]byte(canonical.String())))))
}

// TestSignatureExample uses the "GET Object" example of the AWS documentation.
func TestSignatureExample(t *testing.T) {
	r := httptest.NewRequest("GET", "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	r.Header.Set("Range", "bytes=0-9")
	r.Header.Set("x-amz-date", "20130524T000000Z")
	r.Header.Set("x-amz-content-sha256", "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")
	got := expected(r, []string{"host", "range", "x-amz-content-sha256", "x-amz-date"},
		"20130524/us-east-1/s3/aws4_request", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY")
	if want := "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}
