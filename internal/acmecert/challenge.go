package acmecert

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

// Endpoint is where an authority can check the names of the app. The zero value
// is nowhere, so a forgotten value never opens a port.
type Endpoint struct {
	names  tlsconfig.Names
	listen netip.AddrPort
}

// NewEndpoint permits the checks for these names, on this address of the
// container.
//
// All values must come from the platform or from the settings, and never from a
// client. "port80" tells that port 80 of the public address leads to "listen".
func NewEndpoint(names tlsconfig.Names, port80 bool, listen netip.AddrPort) (Endpoint, error) {
	if err := names.Provable(port80); err != nil {
		return Endpoint{}, err
	}
	if !listen.IsValid() || listen.Port() == 0 {
		return Endpoint{}, problem(ReasonEndpoint, "", nil)
	}
	if d := names.Domain(); d != "" {
		// As in tlsconfig, an authority checks only the domain if there is one.
		var err error
		if names, err = tlsconfig.NewNames(d, nil); err != nil {
			return Endpoint{}, err
		}
	}
	return Endpoint{names, listen}, nil
}

// identity finds the name in the endpoint, and returns its one correct form.
func (e Endpoint) identity(name string) (string, bool) {
	if a, err := netip.ParseAddr(name); err == nil {
		for _, ours := range e.names.Addresses() {
			if a.Unmap() == ours {
				return ours.String(), true
			}
		}
		return "", false
	}
	d := e.names.Domain()
	return d, d != "" && strings.EqualFold(name, d)
}

// listenFunc opens a port. Only the tests replace it.
type listenFunc func(context.Context, netip.AddrPort) (net.Listener, error)

func listenTCP(ctx context.Context, at netip.AddrPort) (net.Listener, error) {
	return (&net.ListenConfig{}).Listen(ctx, "tcp", at.String())
}

// Challenge answers the HTTP-01 checks of one order. The port is open only from
// the first Present until the end of the order.
//
// It shows nothing except the answers to the authority, and only for the names
// of the endpoint.
type Challenge struct {
	endpoint Endpoint
	listen   listenFunc

	mu      sync.Mutex
	closed  bool
	server  *http.Server
	served  chan struct{}
	answers map[string]reply
	// fault is the last problem here. A library can hide it in its own error.
	fault error
}

// reply is the answer for one name.
type reply struct{ token, text string }

func newChallenge(e Endpoint, listen listenFunc) *Challenge {
	return &Challenge{endpoint: e, listen: listen, answers: map[string]reply{}}
}

const challengePath = "/.well-known/acme-challenge/"

var (
	// tokenPattern needs 128 bits, as in RFC 8555.
	tokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{22,256}\z`)
	// thumbprintPattern is a SHA-256 hash of the account key.
	thumbprintPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}\z`)
)

// Present shows the answer for a name. The library calls it before it tells the
// authority to check. "keyAuthorization" is the complete text of the answer.
//
// It accepts only the format of HTTP-01, so that nobody can publish other
// content here.
func (c *Challenge) Present(ctx context.Context, name, token, keyAuthorization string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	err := c.present(ctx, name, token, keyAuthorization)
	if err != nil {
		c.fault = err
	}
	return err
}

func (c *Challenge) present(ctx context.Context, name, token, text string) error {
	name, ours := c.endpoint.identity(name)
	thumbprint, matches := strings.CutPrefix(text, token+".")
	switch {
	case c.closed:
		return problem(ReasonChallenge, "the request is over", nil)
	case !ours:
		return problem(ReasonChallenge, "it is for a different name", nil)
	case !matches || !tokenPattern.MatchString(token) || !thumbprintPattern.MatchString(thumbprint):
		return problem(ReasonChallenge, "its format is wrong", nil)
	}
	if c.server == nil {
		l, err := c.listen(ctx, c.endpoint.listen)
		if err != nil {
			return problem(ReasonBusyPort, "", err)
		}
		c.serve(l)
	}
	c.answers[name] = reply{token, text}
	return nil
}

func (c *Challenge) serve(l net.Listener) {
	// The timeouts are short, because everybody can connect.
	c.server = &http.Server{Handler: c, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second,
		MaxHeaderBytes: 8 << 10, ErrorLog: log.New(io.Discard, "", 0)}
	c.server.SetKeepAlivesEnabled(false)
	c.served = make(chan struct{})
	go func(s *http.Server, done chan struct{}) {
		defer close(done)
		_ = s.Serve(l)
	}(c.server, c.served)
}

// CleanUp removes an answer after its check.
func (c *Challenge) CleanUp(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, r := range c.answers {
		if r.token == token {
			delete(c.answers, name)
		}
	}
}

func (c *Challenge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	// A different host has an empty name, and never an answer.
	name, _ := c.endpoint.identity(strings.Trim(host, "[]"))
	c.mu.Lock()
	found, waits := c.answers[name]
	c.mu.Unlock()
	if !waits || r.Method != http.MethodGet || r.URL.EscapedPath() != challengePath+found.token {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, found.text)
}

func (c *Challenge) problem() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fault
}

// close ends the order. A library that continues cannot open the port again.
func (c *Challenge) close() {
	c.mu.Lock()
	c.closed = true
	clear(c.answers)
	server, served := c.server, c.served
	c.mu.Unlock()
	if server != nil {
		_ = server.Close()
		<-served
	}
}
