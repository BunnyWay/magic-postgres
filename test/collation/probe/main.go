// The probe runs the collation check inside a container, because a server that
// is still closed has only a Unix socket. It prints the decision as JSON.
package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/internal/collation"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	config, err := pgx.ParseConfig("host=/var/run/postgresql user=postgres dbname=template1 sslmode=disable")
	if err != nil {
		log.Fatal(err)
	}
	evidence, err := collation.Inspect(ctx, config)
	if err != nil {
		log.Fatal(err)
	}
	json.NewEncoder(os.Stdout).Encode(collation.Decide(evidence))
}
