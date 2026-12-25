package backup

import (
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
	var statuses []int
	var bodies []string
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPut || r.URL.Path != "/zone/magic-postgres/shop/restore.json" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		bodies = append(bodies, string(body))
		status := statuses[0]
		if len(statuses) > 1 {
			statuses = statuses[1:]
		}
		if status == http.StatusFound {
			w.Header().Set("Location", "/other")
		}
		w.WriteHeader(status)
	}))
	defer s.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	c := Config{Endpoint: strings.TrimPrefix(s.URL, "https://"), Region: "de", Bucket: "zone", SecretKey: "secret-key", Name: "shop", CAFile: ca}
	for name, x := range map[string]struct {
		statuses []int
		sent     int
		problem  string
	}{
		"good":        {[]int{200}, 1, ""},
		"slow down":   {[]int{503, 500, 200}, 3, ""},
		"denied":      {[]int{403}, 1, "S3 refuses the key"},
		"redirect":    {[]int{302}, 1, "302"},
		"no such":     {[]int{404}, 1, "404"},
		"long outage": {[]int{503}, 0, "S3 does not answer"},
	} {
		statuses, bodies = x.statuses, nil
		err := c.put(t.Context(), "/magic-postgres/shop/restore.json", []byte("record"), 100*time.Millisecond, 10*time.Millisecond)
		if (err == nil) != (x.problem == "") || err != nil && (!strings.Contains(err.Error(), x.problem) || strings.Contains(err.Error(), "secret-key")) {
			t.Errorf("%s: %v, want %q", name, err, x.problem)
		}
		if x.sent > 0 && len(bodies) != x.sent || bodies[0] != "record" {
			t.Errorf("%s: %q", name, bodies)
		}
	}
	// Without the certificate, nothing goes out.
	bodies, c.CAFile = nil, ""
	if err := c.put(t.Context(), "/magic-postgres/shop/restore.json", nil, 20*time.Millisecond, 10*time.Millisecond); err == nil || len(bodies) > 0 {
		t.Errorf("%v %q", err, bodies)
	}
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
