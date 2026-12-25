package server

import (
	"slices"
	"strings"
	"testing"
)

func TestAnswer(t *testing.T) {
	const head = "\nPostgreSQL stand-alone backend 19.0\nbackend> \t 1: answer\t(typeid = 25, len = -1, typmod = -1, byval = f)\n\t----\n"
	const tail = "\"\t(typeid = 25, len = -1, typmod = -1, byval = f)\n\t----\nbackend> "
	for out, want := range map[string]string{
		head + "\t 1: answer = \"shop" + tail: "shop",
		head + "\t 1: answer = \"" + tail:     "",
		// The name of an index can look like the end of the line.
		head + "\t 1: answer = \"a\"\t(typeid = b" + tail: "a\"\t(typeid = b",
	} {
		if got, found := answer(out); !found || got != want {
			t.Errorf("%q, %v, want %q", got, found, want)
		}
	}
	for _, out := range []string{"", head, head + "\t 1: answer = \"cut"} {
		if got, found := answer(out); found {
			t.Errorf("%q gives the answer %q", out, got)
		}
	}
}

func TestPrivateOptions(t *testing.T) {
	s := &Server{sockets: Sockets, preload: "pg_cron, pg_stat_statements", Backups: true,
		TLS: TLS{File: "/tls", Public: true}, Archive: &Archive{Command: "send"}, Held: [][2]string{{"held", "yes"}}}
	p := s.private("/private")
	for name, want := range map[string]string{
		"listen_addresses": "", "unix_socket_directories": "/private", "shared_preload_libraries": "pg_stat_statements",
		"max_logical_replication_workers": "0", "autovacuum": "off", "archive_mode": "on", "archive_command": "", "held": "yes",
	} {
		if got := last(p.fixed(), name); got != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
	// The next normal start must not change.
	if last(s.fixed(), "listen_addresses") != "*" || last(s.fixed(), "archive_command") != "send" || !strings.Contains(last(s.fixed(), "shared_preload_libraries"), jobs) || len(s.Held) != 1 {
		t.Errorf("the private server changed the normal one: %v", s.fixed())
	}
	s.Backups = false
	if slices.ContainsFunc(s.private("/private").fixed(), func(o [2]string) bool { return o[0] == "archive_mode" }) {
		t.Error("without backups, the customer decides about the archive")
	}
}
