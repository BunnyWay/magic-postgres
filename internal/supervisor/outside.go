package supervisor

import (
	"context"
	"crypto/sha256"
	"errors"
	"path/filepath"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/access"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/settings"
	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

const (
	// lookAgain is the time between two looks at the certificate.
	lookAgain = 10 * time.Second
	// loadTime is the longest time that Postgres needs to load a certificate.
	loadTime = 10 * time.Second
)

// outside decides if other computers can connect, and looks after the
// certificate while the database runs.
//
// Only the setting for the allowed addresses opens the database. The public
// address from the platform is only for the certificate.
type outside struct {
	// rules are for the first connection.
	rules string
	// open tells that the networks can connect now.
	open     bool
	networks tlsconfig.Networks
	manager  *tlsconfig.Manager
	// renewal is nil without port 80 of a public address, or with a certificate of
	// the customer. If not, it looks after the certificate.
	renewal *renewal

	// environ has the settings, if the certificate is from the customer.
	environ []string
	// used is the last pair that went to the manager. suspect is the last one
	// that was wrong.
	used, suspect [sha256.Size]byte
	// said has the warnings of the last look, so that none repeats.
	said map[string]bool
}

func reason(err error) string { return "The reason: " + err.Error() + "." }

// secure prepares the network for the next start of Postgres. The volume has a
// complete database now. A problem never stops the database, but then only the
// pod can connect.
func (s *supervisor) secure(environ []string) {
	s.outside = outside{rules: access.Pod}
	supplied, allowed := s.values.IsSet(settings.TLSCertificate), s.values.IsSet(settings.AllowedIPs)
	switch {
	case supplied && !allowed:
		s.say(message.CertificateUnused)
		return
	case !supplied && !s.automatic(environ) && !allowed:
		return
	}
	err := s.public(environ, supplied, allowed)
	switch {
	case err == nil:
		return
	case !allowed:
		// The database works as without an endpoint.
		s.outside.renewal = nil
		s.say(message.CertificateImpossible, reason(err))
		return
	case supplied:
		// The app must continue, also if it uses TLS. Postgres listens only on
		// localhost now, so nobody outside gets this certificate.
		if state, err := s.certificate(tlsconfig.Config{}); err == nil {
			s.server.TLS = server.TLS{File: state.File}
		}
	}
	s.outside.renewal = nil
	s.say(message.OutsideClosed, reason(err))
}

// public prepares the certificate, and connections from outside if the customer
// allowed some.
func (s *supervisor) public(environ []string, supplied, allowed bool) error {
	o := &s.outside
	var c tlsconfig.Config
	if supplied {
		var err error
		certificate, key := s.values.Get(settings.TLSCertificate), s.values.Get(settings.TLSKey)
		if c.Provided, err = tlsconfig.Parse([]byte(certificate), []byte(key), time.Now()); err != nil {
			return err
		}
		o.environ, o.used = environ, sum(certificate, key)
	}
	unkept := message.CertificateNotStored
	if o.renewal != nil {
		c.Names, c.Issuer, unkept = o.renewal.names, o.renewal.issuer, message.CertificateNotKept
	}
	state, err := s.certificate(c)
	if err != nil {
		return err
	}
	if o.renewal != nil {
		o.renewal.manager = o.manager
	}
	if allowed {
		if o.networks, err = tlsconfig.ParseNetworks(s.values.Get(settings.AllowedIPs)); err != nil {
			return err
		}
		who, err := state.Open(o.networks)
		if err != nil {
			return err
		}
		o.rules, o.open = access.Outside(who), true
	}
	if state.Warning != nil {
		s.say(unkept, reason(state.Warning))
	}
	s.server.TLS = server.TLS{File: state.File, Public: allowed}
	return nil
}

func sum(certificate, key string) [sha256.Size]byte {
	return sha256.Sum256([]byte(certificate + "\x00" + key))
}

// certificate publishes the pair of the customer, the last one of an authority,
// or a self-signed one. Our own ones stay next to the database: on the same
// volume, but never in a backup.
func (s *supervisor) certificate(c tlsconfig.Config) (tlsconfig.State, error) {
	var err error
	c.Store, err = tlsconfig.OpenFolder(s.data+".tls", s.data, tlsconfig.NoGroup)
	if err != nil {
		return tlsconfig.State{}, err
	}
	c.Active, err = tlsconfig.OpenFolder(filepath.Join(server.Folder, "tls"), s.data, s.server.Group())
	if err != nil {
		return tlsconfig.State{}, err
	}
	if s.outside.manager, err = tlsconfig.New(c); err != nil {
		return tlsconfig.State{}, err
	}
	return s.outside.manager.Prepare()
}

// tls is the line for the summary of the start.
func (s *supervisor) tls() string {
	const closed = "Connections from outside are not possible."
	switch {
	case s.server.TLS.File == "":
		return "TLS: none. " + closed
	case !s.outside.open:
		return "TLS: only inside the app. " + closed
	}
	state := s.outside.manager.State()
	return "TLS: " + string(state.Trust) + ", until " + state.Ends.UTC().Format(time.RFC3339) + ". " + shownAs(state)
}

func shownAs(state tlsconfig.State) string {
	return "The SHA-256 fingerprint is " + state.Fingerprint + "."
}

var errOther = errors.New("Postgres does not use the certificate")

// serves waits until Postgres shows the certificate of the manager to a client.
func (s *supervisor) serves(ctx context.Context, r *server.Running) error {
	want := s.outside.manager.State().Fingerprint
	for deadline := time.Now().Add(loadTime); ; {
		c, err := r.Certificate(ctx)
		if err == nil && tlsconfig.Fingerprint(c) == want {
			return nil
		}
		if time.Now().After(deadline) {
			return errOther
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.Done():
			return server.ErrStopped
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// prove looks at the certificate before the first connection. Without a good
// one, only the pod can connect. With an authority, the renewal looks at it, and
// never closes the access.
func (s *supervisor) prove(ctx context.Context, r *server.Running) error {
	if !s.outside.open || s.outside.renewal != nil {
		return nil
	}
	err := s.serves(ctx, r)
	if err == errOther {
		s.outside.rules, s.outside.open = access.Outside(tlsconfig.InternalOnly()), false
		s.say(message.OutsideClosed, reason(err))
		return nil
	}
	return err
}

// watch renews the certificate next to the database. The answer stops this.
func (s *supervisor) watch(r *server.Running) (stop func()) {
	if w := s.outside.renewal; w != nil {
		return w.run(r)
	}
	if !s.server.TLS.Public {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			wait := lookAgain
			// The end of the certificate is also the end of the access.
			if left := time.Until(s.outside.manager.State().Ends); left > 0 {
				wait = min(wait, left+time.Second)
			}
			select {
			case <-ctx.Done():
				return
			case <-r.Done():
				return
			case <-time.After(wait):
				s.renew(ctx, r)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// renew is one look at the certificate.
func (s *supervisor) renew(ctx context.Context, r *server.Running) {
	o := &s.outside
	before := o.said
	o.said = map[string]bool{}
	warn := func(m message.Message, err error) {
		text := m.Code + err.Error()
		if !before[text] {
			s.say(m, reason(err))
		}
		o.said[text] = true
	}
	if err := o.reread(); err != nil {
		warn(message.CertificateKept, err)
	}
	state, changed, err := o.manager.Refresh(ctx)
	switch {
	case ctx.Err() != nil:
		return
	case err != nil && time.Now().After(o.manager.State().Ends):
		s.shut(r)
		warn(message.OutsideClosed, err)
		return
	case err != nil:
		warn(message.CertificateKept, err)
		return
	case state.Warning != nil:
		warn(message.CertificateNotStored, state.Warning)
	}
	if !changed && o.open {
		return
	}
	if changed {
		// Without the signal, the next step finds the old certificate.
		r.Reload()
	}
	if err := s.serves(ctx, r); err != nil {
		if err != errOther {
			return
		}
		if !changed || o.manager.Rollback() != nil {
			s.shut(r)
			warn(message.OutsideClosed, err)
			return
		}
		r.Reload()
		warn(message.CertificateKept, err)
		return
	}
	if changed {
		o.manager.Confirm()
	}
	if !o.open {
		who, err := state.Open(o.networks)
		if err == nil {
			err = s.server.Rules(r, access.Outside(who))
		}
		if err != nil {
			warn(message.OutsideClosed, err)
			return
		}
		o.open = true
	}
	s.say(message.CertificateNew, shownAs(state))
}

// shut ends the access from outside. If this fails, the next look tries again.
func (s *supervisor) shut(r *server.Running) {
	if s.outside.open && s.server.Rules(r, access.Outside(tlsconfig.InternalOnly())) == nil {
		s.outside.open = false
	}
}

// reread takes a new pair from the files of the customer.
func (o *outside) reread() error {
	if o.environ == nil {
		return nil
	}
	certificate, key := settings.Pair(o.environ)
	now := sum(certificate, key)
	if now == o.used {
		return nil
	}
	pair, err := tlsconfig.Parse([]byte(certificate), []byte(key), time.Now())
	if err != nil {
		// Maybe only one of the two files is new. So the second look decides.
		if now != o.suspect {
			o.suspect = now
			return nil
		}
		return err
	}
	o.used = now
	return o.manager.Provide(pair)
}
