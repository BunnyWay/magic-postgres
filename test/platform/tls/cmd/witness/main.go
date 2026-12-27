// Command witness is the program for the second computer of the package tls. It tries the public
// address without a password, and logs in only if the request has one. The guide is test/platform/tls/README.md.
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
	key := flag.String("key", "", "file with the key of this computer. Without -request, the program makes it, and shows the public key")
	flag.Parse()
	if err := run(*request, *answer, *key); err != nil {
		fmt.Fprintln(os.Stderr, "witness:", err)
		os.Exit(1)
	}
}

func run(request, answer, key string) error {
	if request == "" && key != "" {
		public, err := witness.Key(key)
		if err == nil {
			fmt.Println("key=" + public)
		}
		return err
	}
	r, err := witness.Load(request)
	if err != nil {
		return err
	}
	password, err := r.Open(key)
	if err != nil {
		return err
	}
	a, err := witness.Try(context.Background(), witness.Direct, r, password)
	if err != nil {
		return err
	}
	if err := a.Save(answer); err != nil {
		return err
	}
	fmt.Printf("with_tls=%s without_tls=%s login=%s address_seen_by_server=%s\n", a.Encrypted, a.Plain, a.Login, a.Seen)
	return nil
}
