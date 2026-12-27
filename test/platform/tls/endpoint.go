package tls

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

// addArgs opens only port 5432, and only as Anycast. The answer of the command has only
// the type and the ports, so the ID comes from the list.
func addArgs(app, profile string) []string {
	return []string{"apps", "endpoints", "add", "--id", app, "--container", database, "--type", anycast,
		"--public-port", strconv.Itoa(port), "--container-port", strconv.Itoa(port), "--no-ssl", "--profile", profile, "--output", "json"}
}

func (d *Driver) removeArgs(id string) []string {
	return []string{"apps", "endpoints", "remove", id, "--id", d.book.App.ID, "--force", "--profile", d.book.Config.Profile, "--output", "json"}
}

// onlyPorts is how the CLI writes one mapping: PUBLIC→CONTAINER. It writes several ones
// with ", " between them, and only the port of the container if there is no public one.
var onlyPorts = mapped([]int{port})

// listed is one entry of "apps endpoints list" with --output json. A preflight on the
// platform with the CLI 0.22.0 confirmed the fields and their kinds. The form of Ports
// is from the source of the CLI, packages/cli/src/commands/apps/endpoints/list.ts.
//
// A later live run recorded Type as "anycast", and Host as an IPv4 address with the public
// port. The run accepts only this form.
type listed struct {
	ID        string `json:"id"`
	Container string `json:"container"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Host      string `json:"host"`
	// SSL was null for Anycast. True means that the platform ends TLS.
	SSL   jsontext.Value `json:"ssl"`
	Ports string         `json:"ports"`
}

// problems lists all differences to the only correct endpoint, without the host. So one
// run shows each unknown value.
func (x listed) problems(container, ports string) (list []string) {
	add := func(bad bool, text string) {
		if bad {
			list = append(list, text)
		}
	}
	add(x.Container != container, "the endpoint does not belong to the container "+container)
	add(x.Name == "", "the endpoint has no name")
	if strings.EqualFold(x.Type, anycast) {
		add(x.Type != anycast, fmt.Sprintf("the type is %q, and only %q is known", x.Type, anycast))
	} else {
		add(true, "the endpoint is not Anycast")
	}
	add(string(x.SSL) == "true", "the platform ends TLS, so this is no raw TCP")
	add(string(x.SSL) != "true" && string(x.SSL) != "null", "ssl is not null, so nobody knows if this is raw TCP")
	add(x.Ports != ports, "the endpoint does not have exactly the port "+ports)
	return list
}

// address accepts only a public IPv4 address with the public port. The error tells the
// form of a different host, but not the host.
func (x listed) address(port uint16) (string, error) {
	to, err := netip.ParseAddrPort(x.Host)
	_, alone := netip.ParseAddr(x.Host)
	form := "a name or an unknown text"
	switch {
	case x.Host == "":
		return "", platform.Plain("the endpoint has no address yet")
	case err == nil && to.Port() != port:
		form = "an address with a different port"
	case err == nil && witness.PublicIPv4(to.Addr()):
		return to.Addr().String(), nil
	case err == nil && to.Addr().Is4():
		form = "an address that is not public"
	case err == nil:
		form = "an IPv6 address"
	case alone == nil:
		form = "an address without a port"
	}
	return "", platform.Plain(fmt.Sprintf("the host is not one public IPv4 address with the port %d, but %s", port, form))
}

// endpointID needs only the ID, so the cleanup also works with an entry that inspect
// refuses.
func endpointID(entry jsontext.Value) string {
	var x struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(entry, &x) != nil || !identity.MatchString(x.ID) {
		return ""
	}
	return x.ID
}

// endpoints returns the endpoints of the app of this run. Null is no empty list.
func (d *Driver) endpoints(ctx context.Context) ([]jsontext.Value, error) {
	out, err := d.read(ctx, platform.ListEndpoints)
	if err != nil {
		return nil, err
	}
	var list []jsontext.Value
	if json.Unmarshal(out, &list) != nil || list == nil {
		return nil, platform.Plain("the list of the endpoints does not have the known form")
	}
	return list, nil
}

// inspect wants exactly one endpoint: Anycast without TLS of the platform, only port
// 5432, and one public IPv4 address. It saves the ID and the address at the first look
// that has them, and wants the same ones at each later look. Until then, a different
// host can be a temporary value: the run does not accept it, and looks again.
func (d *Driver) inspect(ctx context.Context) error {
	list, err := d.endpoints(ctx)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return platform.Plain("the app has no endpoint")
	}
	e := &d.state.Endpoint
	if !e.Seen {
		e.Seen = true
		if err := d.saveState(); err != nil {
			return err
		}
	}
	if len(list) > 1 {
		return stop("the app has a second endpoint")
	}
	var x listed
	if json.Unmarshal(list[0], &x, json.RejectUnknownMembers(true)) != nil {
		return stop("the endpoint does not have the form of the CLI " + platform.HelpVersion)
	}
	if !identity.MatchString(x.ID) || e.ID != "" && e.ID != x.ID {
		return stop("the endpoint does not have a usable ID, or a different one")
	}
	problems := x.problems(d.container(), mapped(d.ports()))
	address, waiting := x.address(uint16(d.ports()[0]))
	if e.Address != "" && e.Address != address {
		problems = append(problems, "the endpoint has a different address than before")
	}
	// The cleanup needs the address also for an endpoint that the run refuses.
	if e.ID == "" || e.Address == "" && address != "" {
		if e.ID, e.State = x.ID, reliability.Owned; e.Address == "" {
			e.Address = address
		}
		if err := d.saveState(); err != nil {
			return err
		}
	}
	if len(problems) > 0 {
		if waiting != nil {
			problems = append(problems, waiting.Error())
		}
		return stop(strings.Join(problems, "; "))
	}
	return waiting
}

// appMissing is true only for the documented 404 of the API for exactly this app. A
// failed list of the endpoints alone proves nothing.
func (d *Driver) appMissing(ctx context.Context) bool {
	id := d.book.App.ID
	args := []string{"api", "GET", "/mc/apps/" + id, "--profile", d.book.Config.Profile, "--output", "json"}
	reply, err := d.call(ctx, emptyDir, d.Time.Call, args, strings.Join(args, " "))
	var no struct {
		Status int `json:"status"`
		Error  struct {
			Title    string `json:"title"`
			Status   int    `json:"status"`
			Instance string `json:"instance"`
		} `json:"error"`
	}
	return err == nil && reply.Code == platform.NotFoundCode && json.Unmarshal(reply.Out, &no) == nil && no.Status == 404 &&
		no.Error.Status == 404 && no.Error.Title == "Not Found" && no.Error.Instance == "/v3/apps/"+id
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
	d.peer, err = witness.NewPeer(netip.AddrPortFrom(netip.MustParseAddr(address), port).String(), d.state.Name, d.state.Print, d.state.CA)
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
		list, err := d.endpoints(ctx)
		if err != nil {
			if looks = 0; d.appMissing(ctx) {
				return stop("the app does not exist any more")
			}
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
			id := endpointID(x)
			if id == "" {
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
	if len(d.state.Ports) > 0 {
		return d.shutPorts(ctx)
	}
	if d.state.ACME || len(d.state.Shown) > 0 { // The server showed more than one certificate.
		return d.silentACME(ctx)
	}
	if err := d.connectTo(d.state.Endpoint.Address); err != nil {
		return err
	}
	looks := 0
	return d.until(ctx, d.Time.Gone, "proof that the public address is closed", func() error {
		if o, _, err := d.peer.Knock(ctx, d.Dial, true); !closed(o, err) {
			looks = 0
			return platform.Plain("the last answer of the address: " + string(o))
		}
		if looks++; looks < d.Time.Looks {
			return platform.Plain("too few looks")
		}
		return nil
	})
}
