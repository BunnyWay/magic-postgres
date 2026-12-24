package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestViewer(t *testing.T) {
	server := httptest.NewServer(&viewer{})
	defer server.Close()
	for _, body := range []string{`{"event":"first"}`, `{"event":"second"}`} {
		if _, err := http.Post(server.URL, "application/json", strings.NewReader(body)); err != nil {
			t.Fatal(err)
		}
	}
	response, err := http.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	page, _ := io.ReadAll(response.Body)
	if second, first := strings.Index(string(page), "second"), strings.Index(string(page), "first"); second < 0 || first < second {
		t.Errorf("the newest alert must be first:\n%s", page)
	}
}
