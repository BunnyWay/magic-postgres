package tls

import (
	"context"
	"errors"
	"io"
	"syscall"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// Port6432 maps the public port to the standard PostgreSQL port.
const Port6432 Case = "port-6432"

const listenerScript = identity + ` -c "select 'listen=' || current_setting('listen_addresses')"`

func (d *Driver) testPort(ctx context.Context) error {
	if err := d.Version(ctx); err != nil {
		return err
	}
	var password, system string
	return d.follow([]task{
		{"Deploy one app with public port 6432 and container port 5432", func() (_ map[string]string, err error) {
			password, err = d.deploy(ctx)
			return nil, err
		}},
		{"The default policy refuses external connections", func() (map[string]string, error) {
			if err := d.until(ctx, d.Time.Ready, "local listener", func() error {
				if err := d.live(ctx, true); err != nil {
					return err
				}
				d.planned = [][]string{d.execArgs(listenerScript)}
				got, err := d.facts(ctx, listenerScript)
				d.planned = nil
				if err != nil {
					return err
				}
				if !digits.MatchString(got["system_id"]) {
					return platform.Plain("the database has no identity yet")
				}
				if got["listen"] != "localhost" {
					return stop("the default policy does not limit PostgreSQL to localhost")
				}
				system = got["system_id"]
				return d.connectTo(d.state.Endpoint.Address)
			}); err != nil {
				return nil, err
			}
			if err := d.refusedOutside(ctx); err != nil {
				return nil, err
			}
			d.result.DefaultClosed = "proven"
			return map[string]string{"system_id": system, "listen": "localhost"}, nil
		}},
		{"Add the first computer to ALLOWED_IPS and log in with TLS", func() (map[string]string, error) {
			if err := d.set(ctx, "ALLOWED_IPS="+d.spec.Allow); err != nil {
				return nil, err
			}
			if err := d.sameDatabase(ctx, system); err != nil {
				return nil, err
			}
			facts, err := d.enter(ctx, password, system)
			if err == nil {
				d.result.Listed = "proven"
			}
			return facts, err
		}},
		d.denial(ctx),
	})
}

// A timeout or a different server cannot prove refusal. The later login uses the same endpoint.
func (d *Driver) refusedOutside(ctx context.Context) error {
	return d.Several(ctx, d.Time.Ready, "refusal on the public port", func() error {
		for _, encrypted := range []bool{false, true} {
			o, _, err := d.peer.Knock(ctx, d.Dial, encrypted)
			if o != Unreachable && o != Unknown {
				return stop("a server answers on the public port with the default policy")
			}
			if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, syscall.ECONNRESET) && !errors.Is(err, io.EOF) {
				return platform.Plain("no proof of a connection refusal")
			}
		}
		return nil
	})
}
