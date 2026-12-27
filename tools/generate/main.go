// Command generate writes the settings into the README, the page on Docker Hub, and
// the Dockerfile.
package main

import (
	"log"
	"os"

	"github.com/BunnyWay/magic-postgres/internal/settings"
)

func main() {
	for name, update := range map[string]func(string) (string, error){
		"README.md":          settings.UpdateTables,
		"docs/docker-hub.md": settings.UpdateTables,
		"Dockerfile":         settings.UpdateDockerfile,
	} {
		old, err := os.ReadFile(name)
		if err != nil {
			log.Fatal(err)
		}
		updated, err := update(string(old))
		if err != nil {
			log.Fatal(name, ": ", err)
		}
		if err := os.WriteFile(name, []byte(updated), 0o644); err != nil {
			log.Fatal(err)
		}
	}
}
