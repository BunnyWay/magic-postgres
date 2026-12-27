// Command witness is the program for the second computer of "tls run". It tries the public
// address without a password. The guide is test/platform/tls/README.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

func main() {
	request, answer := flag.String("request", "", "file from the first computer"), flag.String("out", "", "new file for the answer")
	flag.Parse()
	if err := run(*request, *answer); err != nil {
		fmt.Fprintln(os.Stderr, "witness:", err)
		os.Exit(1)
	}
}

func run(request, answer string) error {
	r, err := witness.Load(request)
	if err != nil {
		return err
	}
	a, err := witness.Try(context.Background(), witness.Direct, r)
	if err != nil {
		return err
	}
	if err := a.Save(answer); err != nil {
		return err
	}
	fmt.Printf("with_tls=%s without_tls=%s address_seen_by_server=%s\n", a.Encrypted, a.Plain, a.Seen)
	return nil
}
