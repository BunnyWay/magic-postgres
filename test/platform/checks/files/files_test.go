package files

import (
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestEntries has a list with two pages, and one wrong fact in it. A list that is not complete could
// hide a changed file.
func TestEntries(t *testing.T) {
	first := `<ListBucketResult><Name>zone</Name><IsTruncated>true</IsTruncated><NextContinuationToken>2</NextContinuationToken>` +
		`<Contents><Key>a/1</Key><Size>3</Size><LastModified>today</LastModified><ETag>"x"</ETag></Contents></ListBucketResult>`
	second := `<ListBucketResult><Name>zone</Name><IsTruncated>false</IsTruncated><Contents><Key>a/2</Key><Size>4</Size></Contents></ListBucketResult>`
	for name, x := range map[string]struct {
		status        int
		first, second string
		want          string
	}{
		"good":              {200, first, second, ""},
		"different zone":    {200, strings.Replace(first, ">zone<", ">other<", 1), second, "different zone"},
		"file two times":    {200, first, strings.Replace(second, "a/2", "a/1", 1), "two times"},
		"different place":   {200, first, strings.Replace(second, "a/2", "b/2", 1), "different place"},
		"no word about end": {200, first, strings.Replace(second, "<IsTruncated>false</IsTruncated>", "", 1), "not readable"},
		"no next page":      {200, strings.Replace(first, ">2<", "><", 1), second, "does not end"},
		"same page again":   {200, first, strings.Replace(first, "a/1", "a/2", 1), "does not end"},
		"refused":           {403, first, second, "403"},
		"no list":           {200, "<Error/>", second, "not readable"},
	} {
		z, err := Bunny(platform.Regions[0].Zone, "zone", "password")
		if err != nil {
			t.Fatal(err)
		}
		z.HTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			q, text := r.URL.Query(), x.first
			if q.Get("prefix") != "a/" || r.Method != http.MethodGet || r.Header.Get("Authorization") == "" {
				t.Errorf("%s: %s %s", name, r.Method, r.URL)
			}
			if q.Get("continuation-token") == "2" {
				text = x.second
			}
			return &http.Response{StatusCode: x.status, Body: io.NopCloser(strings.NewReader(text))}, nil
		})
		got, err := z.Entries(t.Context(), "a/")
		if x.want != "" {
			if err == nil || !strings.Contains(err.Error(), x.want) {
				t.Errorf("%s: %v", name, err)
			}
		} else if err != nil || got["a/1"] != (Entry{3, "today", `"x"`}) || !slices.Equal(slices.Sorted(maps.Keys(got)), []string{"a/1", "a/2"}) {
			t.Errorf("%v %v", got, err)
		}
	}
}

// TestReadOnly wants no change of a zone without the right of the tool.
func TestReadOnly(t *testing.T) {
	z, err := Bunny(platform.Regions[0].Zone, "zone", "password")
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	z.HTTP.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		sent++
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
	for _, write := range []bool{false, true} {
		z.Write = write
		if err := z.Put(t.Context(), "key", []byte("x")); (err == nil) != write || (sent == 1) != write {
			t.Errorf("write=%t: %d requests, %v", write, sent, err)
		}
	}
}
