package backup

import (
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestSignature uses the first example in the documentation of the signature
// of Amazon S3, version 4.
func TestSignature(t *testing.T) {
	r, _ := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	r.Header.Set("Range", "bytes=0-9")
	signRequest(r, nil, "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "us-east-1", time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))
	const want = "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if got := r.Header.Get("Authorization"); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestPut(t *testing.T) {
	for name, x := range map[string]struct {
		statuses []int
		limit    time.Duration
		sent     int // zero if the limit decides
		problem  string
	}{
		"good":        {[]int{200}, time.Minute, 1, ""},
		"slow down":   {[]int{503, 500, 200}, time.Minute, 3, ""},
		"denied":      {[]int{403}, time.Minute, 1, "S3 refuses the key"},
		"redirect":    {[]int{302}, time.Minute, 1, "302"},
		"no such":     {[]int{404}, time.Minute, 1, "404"},
		"long outage": {[]int{503}, 2 * time.Second, 0, "S3 does not answer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bodies, err := putTo(t, x.statuses, x.limit, true)
			if (err == nil) != (x.problem == "") || err != nil && (!strings.Contains(err.Error(), x.problem) || strings.Contains(err.Error(), "secret-key")) {
				t.Errorf("%v, want %q", err, x.problem)
			}
			if x.sent > 0 && len(bodies) != x.sent || len(bodies) == 0 || bodies[0] != "record" {
				t.Errorf("%q", bodies)
			}
		})
	}
	t.Run("without the certificate, nothing goes out", func(t *testing.T) {
		t.Parallel()
		if bodies, err := putTo(t, []int{200}, 20*time.Millisecond, false); err == nil || len(bodies) > 0 {
			t.Errorf("%v %q", err, bodies)
		}
	})
}

// putTo writes a record to its own server, and returns what the server got. The
// last status repeats. The server can still work on a request when put gives up,
// so nobody reads the result before the server is closed.
func putTo(t *testing.T, statuses []int, limit time.Duration, trusted bool) (bodies []string, err error) {
	t.Helper()
	var one sync.Mutex
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPut || r.URL.Path != "/zone/magic-postgres/shop/restore.json" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		one.Lock()
		defer one.Unlock()
		bodies = append(bodies, string(body))
		status := statuses[min(len(bodies), len(statuses))-1]
		if status == http.StatusFound {
			w.Header().Set("Location", "/other")
		}
		w.WriteHeader(status)
	}))
	defer s.Close()
	c := Config{Endpoint: strings.TrimPrefix(s.URL, "https://"), Region: "de", Bucket: "zone", SecretKey: "secret-key", Name: "shop"}
	if trusted {
		c.CAFile = filepath.Join(t.TempDir(), "ca.pem")
		if err := os.WriteFile(c.CAFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err = c.put(t.Context(), "/magic-postgres/shop/restore.json", []byte("record"), limit, 10*time.Millisecond)
	s.Close()
	return bodies, err
}

func TestListed(t *testing.T) {
	for text, want := range map[string]string{
		`{".":{"type":"path"}}`: "no",
		`{}`:                    "no",
		`{".":{"type":"path"},"restore.json":{"type":"file","size":3}}`: "yes",
		`{"restore.json":{"type":"file","size":0}}`:                     "yes",
		`{"other":null}`: "error",
		`null`:           "error",
		``:               "error",
	} {
		there, err := listed(Output{Stdout: []byte(text)}, "restore.json")
		if got := map[bool]string{true: "yes", false: "no"}[there]; err != nil && want != "error" || err == nil && got != want {
			t.Errorf("%s: %v %v, want %s", text, there, err, want)
		}
	}
	if _, err := listed(Output{Exit: 1, Stdout: []byte(`{}`)}, "x"); err == nil {
		t.Error("a failure is an answer")
	}
}
