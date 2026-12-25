// Command local runs the services around the database for local work: the S3
// stand-in on port 9000, and a webhook viewer on port 8080.
package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/BunnyWay/magic-postgres/test/s3"
)

func main() {
	s, err := s3.StartAt(":9000", "local-zone", "local-secret-key", "")
	if err != nil {
		log.Fatal(err)
	}
	// The database trusts only this certificate.
	if path := os.Getenv("CA_FILE"); path != "" {
		if err := os.WriteFile(path, s.CA, 0o644); err != nil {
			log.Fatal(err)
		}
	}
	log.Print("S3 stand-in: https://localhost:9000, zone local-zone, key local-secret-key")
	log.Print("Webhook viewer: http://localhost:8080")
	log.Fatal(http.ListenAndServe(":8080", &viewer{}))
}

// viewer keeps each alert that it receives, and shows the newest first.
type viewer struct {
	mu   sync.Mutex
	page string
}

func (v *viewer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprint(w, v.page)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	log.Printf("webhook: %s", body)
	v.page = fmt.Sprintf("%s\n%s\n\n%s", time.Now().Format(time.DateTime), body, v.page)
}
