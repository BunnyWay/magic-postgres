package tls

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
)

const (
	// Web shares one endpoint between PostgreSQL and NGINX.
	Web          Case = "web"
	webContainer      = "web"
	webImage          = "docker.io/library/nginx:alpine@sha256:785835ea65db4bba6f021acc0f3be91b0fef76a53fe41f8588c6698d2aed0606"
)

// The random app name identifies this server even if the platform reuses an address.
func webCommand(app string) []string {
	return []string{"sh", "-ec", `echo 'server { listen 80; return 200 "` + app + `"; }' >/etc/nginx/conf.d/default.conf; exec nginx -g 'daemon off;'`}
}

func (d *Driver) testWeb(ctx context.Context, password string, restart func() error) error {
	var system string
	starts := 0
	plain, _ := d.refusals(ctx)
	check := func() (map[string]string, error) {
		starts++
		if err := d.address(ctx); err != nil {
			return nil, err
		}
		if starts == 1 {
			if err := d.waitSelfSigned(ctx); err != nil {
				return nil, err
			}
		}
		got, err := d.settled(ctx, system)
		if err != nil {
			return nil, err
		}
		system = got["system_id"]
		facts, err := d.enter(ctx, password, system)
		if err != nil {
			return nil, err
		}
		if facts["postgres_start"] != got["started"] {
			return nil, stop("the public address leads to a different PostgreSQL instance")
		}
		if _, err := plain.do(); err != nil {
			return nil, err
		}
		if err := d.watchWeb(ctx); err != nil {
			return nil, err
		}
		after, err := d.settled(ctx, system)
		if err != nil {
			return nil, err
		}
		if after["started"] != got["started"] {
			return nil, stop("PostgreSQL restarts during the HTTP checks")
		}
		if err := d.webLog(ctx, starts); err != nil {
			return nil, err
		}
		facts["fingerprint"], facts["plaintext"], facts["port_80"] = d.peer.Print, "refused", "web"
		return facts, nil
	}
	again := func(name, proof string) task {
		return task{name, func() (map[string]string, error) {
			if err := restart(); err != nil {
				return nil, err
			}
			facts, err := check()
			if err == nil {
				facts[proof] = Pass
			}
			return facts, err
		}}
	}
	return d.follow([]task{
		{"Check HTTP and PostgreSQL with the self-signed certificate", check},
		again("Restart and check the self-signed certificate again", "self_signed_restart"),
		{"Supply a certificate and check HTTP and PostgreSQL", func() (map[string]string, error) {
			p, err := newPair(d.state.Name, time.Now())
			if err != nil {
				return nil, err
			}
			d.usePair(p)
			d.state.Shown = append(d.state.Shown, p.print)
			if err := d.saveState(); err != nil {
				return nil, err
			}
			if err := d.set(ctx, `TLS_CERTIFICATE="`+p.certificate+`"`, `TLS_KEY="`+p.key+`"`); err != nil {
				return nil, err
			}
			if err := d.connectTo(d.state.Endpoint.Address); err != nil {
				return nil, err
			}
			return check()
		}},
		again("Restart and check the supplied certificate again", "supplied_restart"),
	})
}

// Sample both paths for longer than the initial delay of an automatic request.
func (d *Driver) watchWeb(ctx context.Context) error {
	end := time.Now().Add(d.minute())
	for {
		for _, path := range []string{"/", "/.well-known/acme-challenge/" + d.Book.Run} {
			answer, err := d.get80(ctx, path)
			if err != nil {
				return stop("the web server does not answer on port 80")
			}
			head, body, _ := strings.Cut(answer, "\r\n\r\n")
			ok := strings.HasPrefix(head, "HTTP/1.0 200 ") || strings.HasPrefix(head, "HTTP/1.1 200 ")
			if !ok || body != d.Book.App.Name {
				return stop("port 80 gives a different answer for " + path)
			}
		}
		if time.Now().After(end) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(time.Second, d.Time.Poll)):
		}
	}
}

func (d *Driver) webLog(ctx context.Context, starts int) error {
	out, err := d.readLog(ctx, search("MP6"))
	if err != nil {
		return err
	}
	for _, code := range []string{"MP608", "MP611", "MP612", "MP613", "MP614"} {
		counts, err := applog.Codes(out, code)
		if err != nil {
			return err
		}
		if counts[code] != 0 {
			return stop("the log shows " + code + " with automatic certificates off")
		}
	}
	counts, err := applog.Codes(out, "MP615")
	if err != nil {
		return err
	}
	if counts["MP615"] < starts {
		return stop(fmt.Sprintf("the log does not confirm MP615 for all %d starts", starts))
	}
	return nil
}
