// Command pod forwards each connection to the local Postgres port. For
// Postgres, the connection then comes from inside the pod.
package main

import (
	"io"
	"log"
	"net"
)

func main() {
	listener, err := net.Listen("tcp", ":15432")
	if err != nil {
		log.Fatal(err)
	}
	for {
		outside, err := listener.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go func() {
			defer outside.Close()
			inside, err := net.Dial("tcp", "127.0.0.1:5432")
			if err != nil {
				return
			}
			defer inside.Close()
			go func() {
				defer inside.Close()
				io.Copy(inside, outside)
			}()
			io.Copy(outside, inside)
		}()
	}
}
