package alerts

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"time"
)

const (
	// tryTimeout is the limit for one complete call.
	tryTimeout     = 10 * time.Second
	connectTimeout = 3 * time.Second
	// mostAddresses is how many addresses of one name a call tries.
	mostAddresses = 4
)

// network is the only way out. Only the tests of this package can replace its
// parts, and the check of the address is between them. So a test needs a public
// address too, and the customer has no switch that turns the check off.
type network struct {
	lookup  func(ctx context.Context, host string) ([]netip.Addr, error)
	connect func(ctx context.Context, to netip.AddrPort) (net.Conn, error)
}

func internetOnly() network {
	return network{
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		connect: func(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
			d := net.Dialer{Timeout: connectTimeout}
			return d.DialContext(ctx, "tcp", to.String())
		},
	}
}

// dial connects to the address that it checked, and never asks for the name a
// second time. So a name cannot change between the check and the connection.
func (n *network) dial(ctx context.Context, _, to string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, tryTimeout)
	defer cancel()
	host, service, err := net.SplitHostPort(to)
	if err != nil {
		return nil, ReasonFormat
	}
	port, err := strconv.ParseUint(service, 10, 16)
	if err != nil {
		return nil, ReasonFormat
	}
	var all []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		all = append(all, a)
	} else if all, err = n.lookup(ctx, host); err != nil {
		return nil, err
	}
	for _, a := range all {
		// A name with one private address is not safe, even if others are public.
		if !public(a) {
			return nil, ReasonPrivate
		}
	}
	err = ReasonName
	for _, a := range all[:min(len(all), mostAddresses)] {
		var c net.Conn
		if c, err = n.connect(ctx, netip.AddrPortFrom(a.Unmap(), uint16(port))); err == nil {
			return c, nil
		}
	}
	return nil, err
}

// client makes one connection for each call, because alerts are rare. It uses no
// proxy, because a proxy would connect without the check of the address.
func (n *network) client() http.Client {
	return http.Client{
		Transport: &http.Transport{
			DialContext:            n.dial,
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:    tryTimeout,
			DisableKeepAlives:      true,
			DisableCompression:     true,
			MaxResponseHeaderBytes: 16 << 10,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// result is the end of one try. Without a reason, the target has the event. The
// status is there for each answer.
type result struct {
	Failure
	// again tells if a new try can help.
	again bool
	// pause is how long the target asks to wait.
	pause time.Duration
}

// try makes one call. The errors of the client stay here, because they have the
// address of the webhook.
func (d *Dispatcher) try(ctx context.Context, content []byte) (r result) {
	limited, cancel := context.WithTimeout(ctx, tryTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(limited, http.MethodPost, d.url, bytes.NewReader(content))
	if err != nil {
		r.Reason = ReasonFormat
		return r
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "magic-postgres")
	answer, err := d.client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			r.Reason = ReasonStopped
			return r
		}
		r.Reason = explain(err)
		r.again = r.Reason != ReasonPrivate
		return r
	}
	// Nobody needs the text of the answer. This also closes the connection.
	answer.Body.Close()
	r.Status = answer.StatusCode
	switch code := answer.StatusCode; {
	case code >= 200 && code < 300:
		return r
	case code >= 300 && code < 400:
		r.Reason = ReasonRedirect
	case code == http.StatusRequestTimeout, code == http.StatusTooEarly, code == http.StatusTooManyRequests, code >= 500 && code < 600:
		r.Reason, r.again = ReasonBroken, true
		if seconds, err := strconv.Atoi(answer.Header.Get("Retry-After")); err == nil && seconds > 0 {
			r.pause = time.Duration(min(seconds, int(longestWait/time.Second))) * time.Second
		}
	default:
		r.Reason = ReasonRefused
	}
	return r
}

func explain(err error) Reason {
	var (
		own         Reason
		name        *net.DNSError
		certificate *tls.CertificateVerificationError
		slow        net.Error
	)
	switch {
	case errors.As(err, &own):
		return own
	case errors.As(err, &certificate):
		return ReasonCertificate
	case errors.As(err, &name):
		return ReasonName
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &slow) && slow.Timeout():
		return ReasonSlow
	}
	return ReasonConnect
}
