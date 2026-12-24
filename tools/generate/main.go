// Command generate writes the settings table into the README.
package main

import (
	"log"
	"os"

	"github.com/BunnyWay/magic-postgres/internal/settings"
)

func main() {
	old, err := os.ReadFile("README.md")
	if err != nil {
		log.Fatal(err)
	}
	updated, err := settings.UpdateReadme(string(old))
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile("README.md", []byte(updated), 0o644); err != nil {
		log.Fatal(err)
	}
}
