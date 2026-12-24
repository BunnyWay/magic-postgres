package ownership

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestClientRefusesLiveEndpoints(t *testing.T) {
	for _, endpoint := range []string{
		"", "https://de-s3.storage.bunnycdn.com", "http://example.com", "http://10.0.0.1:80",
		"http://169.254.169.254", "http://0.0.0.0:80", "http://localhost:9000",
		"http://127.0.0.1.example.com", "http://user:pass@127.0.0.1:80", "http://127.0.0.1:80/path",
		"http://127.0.0.1:80?x=1", "ftp://127.0.0.1:80",
	} {
		c, err := NewClient(Config{Endpoint: endpoint, Region: testRegion, Zone: testZone, Key: NewSecret(testKey)})
		if c != nil || !errors.Is(err, ErrLiveDisabled) {
			t.Errorf("%q: client %v, error %v", endpoint, c != nil, err)
		} else if endpoint != "" && strings.Contains(err.Error(), endpoint) {
			t.Errorf("the error shows the endpoint: %v", err)
		}
	}
	for _, c := range []Config{
		{Endpoint: "http://127.0.0.1:1", Zone: testZone, Key: NewSecret(testKey)},
		{Endpoint: "http://127.0.0.1:1", Region: testRegion, Key: NewSecret(testKey)},
		{Endpoint: "http://127.0.0.1:1", Region: testRegion, Zone: "a/b", Key: NewSecret(testKey)},
		{Endpoint: "http://127.0.0.1:1", Region: testRegion, Zone: testZone},
	} {
		if _, err := NewClient(c); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
}

func TestClientRoundTrip(t *testing.T) {
	d := startDouble(t, &double{})
	ctx := t.Context()
	put := d.client(t).Put(ctx, "a", []byte("one"), IfAbsent())
	if put.Outcome != Done || put.ETag != etag([]byte("one")) || put.Sent.IsZero() || !put.Answered.After(put.Sent) {
		t.Fatalf("put: %+v", put)
	}
	if got := d.client(t).Put(ctx, "a", []byte("two"), IfAbsent()); got.Outcome != PreconditionFailed {
		t.Fatalf("second create: %+v", got)
	}
	if got := d.client(t).Put(ctx, "a", []byte("two"), IfMatch(put.ETag)); got.Outcome != Done {
		t.Fatalf("update: %+v", got)
	}
	if got := d.client(t).Get(ctx, "a"); got.Outcome != Done || string(got.Body) != "two" || got.ETag != etag([]byte("two")) {
		t.Fatalf("get: %+v", got)
	}
	d.client(t).Put(ctx, "b", []byte("x"), Always())
	first := d.client(t).List(ctx, "", "", 1)
	if first.Outcome != Done || !slices.Equal(first.Keys, []string{"a"}) || first.Next == "" {
		t.Fatalf("page 1: %+v", first)
	}
	if got := d.client(t).List(ctx, "", first.Next, 1); got.Outcome != Done || !slices.Equal(got.Keys, []string{"b"}) || got.Next != "" {
		t.Fatalf("page 2: %+v", got)
	}
	if got := d.client(t).Delete(ctx, "a"); got.Outcome != Done {
		t.Fatalf("delete: %+v", got)
	}
	if got := d.client(t).Get(ctx, "a"); got.Outcome != Missing {
		t.Fatalf("get after delete: %+v", got)
	}
}

func TestClientSendsNoInvalidCondition(t *testing.T) {
	d := startDouble(t, &double{})
	for _, when := range []Condition{{}, IfMatch(""), IfMatch("*"), IfMatch("abc"), IfMatch(`W/"abc"`), IfMatch(`""`), IfMatch("\"a\r\nb\"")} {
		if got := d.client(t).Put(t.Context(), "a", nil, when); got.Outcome != NotSent {
			t.Errorf("%+v: %+v", when, got)
		}
	}
	if n := len(d.log("")); n != 0 {
		t.Fatalf("%d requests", n)
	}
}

func TestClientPutOutcomes(t *testing.T) {
	for _, c := range []struct {
		status int
		code   string
		want   Outcome
	}{
		{200, "", Done}, {201, "", Unknown}, {202, "", Unknown}, {204, "", Unknown}, {206, "", Unknown},
		{307, "", Unknown}, {400, "BadRequest", Unknown}, {400, "NotImplemented", Unsupported},
		{403, "AccessDenied", Unknown}, {404, "NoSuchKey", Missing}, {404, "NoSuchBucket", Unknown},
		{409, "ConditionalRequestConflict", Conflict}, {409, "OperationAborted", Unknown},
		{412, "PreconditionFailed", PreconditionFailed}, {429, "", Unknown},
		{500, "InternalError", Unknown}, {501, "NotImplemented", Unsupported}, {503, "SlowDown", Unknown},
	} {
		d := startDouble(t, &double{intercept: func(w http.ResponseWriter, _ *http.Request, _ string, _ func()) bool {
			if c.code == "" {
				w.WriteHeader(c.status)
			} else {
				refuse(w, c.status, c.code)
			}
			return true
		}})
		if got := d.client(t).Put(t.Context(), "a", nil, IfAbsent()); got.Outcome != c.want || got.Status != c.status {
			t.Errorf("%d %s: %+v, want %v", c.status, c.code, got, c.want)
		}
	}
}

// TestClientSendsOnce proves that the client adds no request of its own.
func TestClientSendsOnce(t *testing.T) {
	d := startDouble(t, &double{intercept: func(http.ResponseWriter, *http.Request, string, func()) bool {
		panic(http.ErrAbortHandler)
	}})
	c := d.client(t)
	for i, got := range []Result{
		c.Get(t.Context(), "a"), c.Get(t.Context(), "a"), c.Put(t.Context(), "a", nil, Always()), c.Delete(t.Context(), "a"),
	} {
		if got.Outcome != Unknown {
			t.Errorf("request %d: %+v", i, got)
		}
	}
	if n := len(d.log("")); n != 4 {
		t.Fatalf("%d requests, want 4", n)
	}

	// net/http repeats a GET if an old connection closes. The client must not
	// have old connections.
	first := true
	d = startDouble(t, &double{intercept: func(w http.ResponseWriter, _ *http.Request, _ string, _ func()) bool {
		if first {
			first = false
			w.WriteHeader(200)
			return true
		}
		panic(http.ErrAbortHandler)
	}})
	c = d.client(t)
	if a, b := c.Get(t.Context(), "a"), c.Get(t.Context(), "a"); a.Outcome != Done || b.Outcome != Unknown || len(d.log("")) != 2 {
		t.Fatalf("%v, %v, %d requests, want 2", a.Outcome, b.Outcome, len(d.log("")))
	}
}

func TestClientFollowsNoRedirect(t *testing.T) {
	other := 0
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { other++ }))
	defer target.Close()
	d := startDouble(t, &double{intercept: func(w http.ResponseWriter, r *http.Request, _ string, _ func()) bool {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		return true
	}})
	if got := d.client(t).Put(t.Context(), "a", []byte("x"), Always()); got.Outcome != Unknown || got.Status != 307 {
		t.Fatalf("%+v", got)
	}
	if other != 0 {
		t.Fatal("the client followed the redirect")
	}
}

func TestClientTimeoutIsUnknown(t *testing.T) {
	d := startDouble(t, &double{intercept: func(_ http.ResponseWriter, r *http.Request, _ string, commit func()) bool {
		commit()
		<-r.Context().Done()
		return true
	}})
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if got := d.client(t).Put(ctx, "a", []byte("x"), IfAbsent()); got.Outcome != Unknown || got.Status != 0 {
		t.Fatalf("%+v", got)
	}
	if !slices.Equal(d.keys(), []string{"a"}) {
		t.Fatal("the server did not store the object, so the test proves nothing")
	}
}

func TestClientDamagedAnswersAreUnknown(t *testing.T) {
	answer := ""
	d := startDouble(t, &double{intercept: func(w http.ResponseWriter, _ *http.Request, _ string, _ func()) bool {
		fmt.Fprint(w, answer)
		return true
	}})
	for _, text := range []string{
		"", "text", "<Other/>", "<ListBucketResult/>", "<ListBucketResult><IsTruncated>maybe</IsTruncated></ListBucketResult>",
		"<ListBucketResult><IsTruncated>true</IsTruncated></ListBucketResult>",
		"<ListBucketResult><IsTruncated>false</IsTruncated>", strings.Repeat(" ", maxListAnswer) + "<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>",
	} {
		answer = text
		if got := d.client(t).List(t.Context(), "", "", 1); got.Outcome != Unknown {
			t.Errorf("%.60q: %+v", text, got)
		}
	}
	answer = strings.Repeat("x", MaxBody+1)
	if got := d.client(t).Get(t.Context(), "a"); got.Outcome != Unknown || got.Body != nil {
		t.Errorf("large object: %v, %d bytes", got.Outcome, len(got.Body))
	}
	// A cut answer after "200 OK" is not a success.
	cut := startDouble(t, &double{intercept: func(w http.ResponseWriter, _ *http.Request, _ string, _ func()) bool {
		w.Header().Set("Content-Length", "10")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}})
	if got := cut.client(t).Put(t.Context(), "a", nil, IfAbsent()); got.Outcome != Unknown {
		t.Errorf("cut answer: %+v", got)
	}
}

func TestClientHidesSecrets(t *testing.T) {
	d := startDouble(t, &double{intercept: func(w http.ResponseWriter, r *http.Request, _ string, _ func()) bool {
		refuse(w, 400, testKey)
		return true
	}})
	c := d.client(t)
	config := d.config()
	text, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	all := string(text)
	for _, v := range []any{config, &config, config.Key, c, *c, c.Put(t.Context(), "a", nil, Always())} {
		all += fmt.Sprintf("%v %+v %#v %s %q %x", v, v, v, v, v, v)
	}
	if strings.Contains(all, testKey) || strings.Contains(all, fmt.Sprintf("%x", testKey)) {
		t.Fatalf("the key is visible: %s", all)
	}
}
