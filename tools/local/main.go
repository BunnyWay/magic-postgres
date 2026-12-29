// Command local runs the S3 stand-in for local work, on port 9000.
package main

import (
	"log"
	"os"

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
	select {}
}
