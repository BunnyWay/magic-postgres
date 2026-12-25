package tls

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
)

// addArgs opens only port 5432, and only as Anycast.
func addArgs(app, profile string) []string {
	return []string{"apps", "endpoints", "add", "--id", app, "--container", database, "--type", anycast,
		"--public-port", strconv.Itoa(port), "--container-port", strconv.Itoa(port), "--profile", profile, "--output", "json"}
}

func (d *Driver) removeArgs(id string) []string {
	return []string{"apps", "endpoints", "remove", id, "--id", d.book.App.ID, "--force", "--profile", d.book.Config.Profile, "--output", "json"}
}

// at returns the value at a place, or nil.
func at(v any, p jsontext.Pointer) any {
	for token := range p.Tokens() {
		switch x := v.(type) {
		case map[string]any:
			v = x[token]
		case []any:
			n, err := strconv.Atoi(token)
			if err != nil || n < 0 || n >= len(x) {
				return nil
			}
			v = x[n]
		default:
			return nil
		}
	}
	return v
}

// places lists the names in an answer without a value, so that a person can correct
// the form after a failed run.
func places(v any) []string {
	var list []string
	var walk func(jsontext.Pointer, any)
	walk = func(p jsontext.Pointer, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				walk(p.AppendToken(k), x)
			}
		case []any:
			if len(v) > 0 {
				walk(p.AppendToken("0"), v[0])
			}
		default:
			list = append(list, fmt.Sprintf("%.80s (%T)", p, v))
		}
	}
	walk("", v)
	slices.Sort(list)
	return list[:min(len(list), 40)]
}

// endpoints returns the endpoints of the app of this run. Null is no empty list.
func (d *Driver) endpoints(ctx context.Context) ([]any, []byte, error) {
	out, err := d.read(ctx, platform.ListEndpoints)
	if err != nil {
		return nil, nil, err
	}
	var list []any
	if json.Unmarshal(out, &list) != nil || list == nil {
		return nil, nil, platform.Plain("the list of the endpoints does not have the known form")
	}
	return list, out, nil
}

// inspect wants exactly one endpoint: Anycast, only port 5432, and one public IPv4
// address. It saves the ID and the address at the first look, and wants the same ones
// at each later look.
func (d *Driver) inspect(ctx context.Context) error {
	list, _, err := d.endpoints(ctx)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return platform.Plain("the app has no endpoint")
	}
	e, f := &d.state.Endpoint, d.state.Form
	if !e.Seen {
		e.Seen = true
		if err := d.saveState(); err != nil {
			return err
		}
	}
	if len(list) > 1 {
		return stop("the app has a second endpoint")
	}
	wrong := func(text string) error {
		return stop(text + ". The answer has these places:\n- " + strings.Join(places(list[0]), "\n- "))
	}
	id, _ := at(list[0], f.ID).(string)
	if !identity.MatchString(id) || e.ID != "" && e.ID != id {
		return wrong("the endpoint does not have a usable ID, or a different one")
	}
	if e.ID == "" {
		e.ID, e.State = id, reliability.Owned
		if err := d.saveState(); err != nil {
			return err
		}
	}
	if kind, _ := at(list[0], f.Type).(string); kind != f.Anycast {
		return wrong("the endpoint is not Anycast")
	}
	ports, _ := at(list[0], f.Ports).([]any)
	if len(ports) != 1 || at(ports[0], f.Public) != float64(port) || at(ports[0], f.Container) != float64(port) {
		return wrong("the endpoint does not have exactly the port 5432")
	}
	text, _ := at(list[0], f.Address).(string)
	if text == "" && e.Address == "" {
		return platform.Plain("the endpoint has no address yet, or the form has a wrong place for it:\n- " + strings.Join(places(list[0]), "\n- "))
	}
	address, err := netip.ParseAddr(text)
	if err != nil || !publicIPv4(address) || e.Address != "" && e.Address != address.String() {
		return wrong("the endpoint does not have one public IPv4 address, or a different one")
	}
	if e.Address == "" {
		e.Address = address.String()
		return d.saveState()
	}
	return nil
}

// publish opens the port. It directly follows the proof that the app is private. After
// a lost answer nobody repeats the command: the run ends, and the cleanup starts.
func (d *Driver) publish(ctx context.Context) error {
	if err := d.live(ctx, false); err != nil {
		return err
	}
	d.state.Endpoint.State, d.state.Endpoint.Began = reliability.Creating, time.Now().UTC()
	if err := d.saveState(); err != nil {
		return err
	}
	if err := d.change(ctx, emptyDir, addArgs(d.book.App.ID, d.book.Config.Profile)); err != nil {
		return err
	}
	if err := d.until(ctx, d.Time.Ready, "complete endpoint", func() error { return d.inspect(ctx) }); err != nil {
		return err
	}
	return d.connectTo(d.state.Endpoint.Address)
}

func (d *Driver) connectTo(address string) (err error) {
	d.peer, err = newPeer(netip.AddrPortFrom(netip.MustParseAddr(address), port).String(), d.state.Name, d.state.Print, d.state.CA)
	return err
}

// unpublish removes each endpoint of the app of this run. Only several empty lists
// are a proof. If this fails, the deletion of the app follows anyway.
func (d *Driver) unpublish(ctx context.Context) error {
	if d.state.Endpoint.Address == "" {
		// The run can stop before it reads the address, and the last proof needs it. A
		// problem here is not important: the list below decides.
		d.until(ctx, d.Time.Poll, "address", func() error { return d.inspect(ctx) })
	}
	looks, tries := 0, 0
	return d.until(ctx, min(d.Time.Gone, 2*time.Minute), "empty list of the endpoints", func() error {
		list, _, err := d.endpoints(ctx)
		if err != nil {
			looks = 0
			return err
		}
		if len(list) == 0 {
			if looks++; looks < d.Time.Looks {
				return platform.Plain("too few looks")
			}
			return nil
		}
		looks, d.state.Endpoint.Seen = 0, true
		if tries++; tries > 3 {
			return stop("three commands did not remove the endpoint")
		}
		var problems []error
		for _, x := range list {
			id, _ := at(x, d.state.Form.ID).(string)
			if !identity.MatchString(id) {
				return stop("an endpoint has no usable ID")
			}
			d.removable = id
			problems = append(problems, d.change(ctx, emptyDir, d.removeArgs(id)))
			d.removable = ""
		}
		return errors.Join(append(problems, platform.Plain("the endpoint was still in the list"))...)
	})
}

// silent proves from this computer that the address does not lead to the database of
// the run any more. The address can belong to a different customer then, so the test
// sends no password, and stops before the login.
func (d *Driver) silent(ctx context.Context) error {
	if err := d.connectTo(d.state.Endpoint.Address); err != nil {
		return err
	}
	looks := 0
	return d.until(ctx, d.Time.Gone, "proof that the public address is closed", func() error {
		if o, _, err := d.peer.knock(ctx, d.Dial, true); !closed(o, err) {
			looks = 0
			return platform.Plain("the last answer of the address: " + string(o))
		}
		if looks++; looks < d.Time.Looks {
			return platform.Plain("too few looks")
		}
		return nil
	})
}
