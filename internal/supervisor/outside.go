package supervisor

import (
	"context"
	"crypto/sha256"
	"errors"
	"path/filepath"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/access"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/replica"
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
// settings.Values.Outside has the rule that opens the database.
type outside struct {
	// who has the networks that the certificate permits.
	who tlsconfig.Outside
	// role is empty until the image proves the slot limit and sets the password.
	role string
	// open tells that the networks can connect now.
	open     bool
	networks tlsconfig.Networks
	manager  *tlsconfig.Manager
	// renewal is nil unless the image uses an automatic certificate.
	renewal *renewal

	// environ has the settings, if the certificate is from the customer.
	environ []string
	// used is the last pair that went to the manager. suspect is the last one
	// that was wrong.
	used, suspect [sha256.Size]byte
	// said has the warnings of the last look, so that none repeats.
	said map[string]bool
}

func (s *supervisor) rules() string {
	o := &s.outside
	if !s.server.TLS.Public {
		return s.guarded(access.Pod)
	}
	return s.permit(o.who, o.role != "" && canBind(o.manager.State()))
}

// permit are the rules while Postgres listens on all addresses.
func (s *supervisor) permit(who tlsconfig.Outside, replicate bool) string {
	return s.guarded(access.Outside(who, s.outside.role, replicate))
}

// guarded keeps the replication role out of a replica. The role comes from the
// primary, together with its password.
func (s *supervisor) guarded(rules string) string {
	if s.replica {
		return access.Without(replica.Name, rules)
	}
	return rules
}

func reason(err error) string { return "The reason: " + err.Error() + "." }

// secure prepares the network for the next start of Postgres. The volume has a
// complete database now. A problem never stops the database, but then only the
// pod can connect.
func (s *supervisor) secure(environ []string) {
	s.outside = outside{}
	supplied, allowed := s.values.IsSet(settings.TLSCertificate), s.values.Outside()
	s.automatic(environ)
	if !allowed {
		if supplied {
			s.say(message.CertificateUnused)
		}
		return
	}
	err := s.public(environ, supplied)
	if err == nil {
		return
	}
	if supplied {
		// The app must continue, also if it uses TLS. Postgres listens only on
		// localhost now, so nobody outside gets this certificate.
		if state, err := s.certificate(tlsconfig.Config{}); err == nil {
			s.server.TLS = server.TLS{File: state.File}
		}
	}
	s.outside.renewal = nil
	s.say(message.OutsideClosed, reason(err))
}

// public prepares the certificate, and the connections from outside.
func (s *supervisor) public(environ []string, supplied bool) error {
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
	if o.networks, err = tlsconfig.ParseNetworks(s.values.Get(settings.AllowedIPs)); err != nil {
		return err
	}
	who, err := state.Open(o.networks)
	if err != nil {
		return err
	}
	o.who, o.open = who, true
	if state.Warning != nil {
		s.say(unkept, reason(state.Warning))
	}
	s.server.TLS = server.TLS{File: state.File, Public: true}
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
	c.Store, err = tlsconfig.OpenFolder(s.home()+".tls", s.data, tlsconfig.NoGroup)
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
	case !s.values.Outside():
		return "TLS: none. " + closed + " The app has no public port 5432, and ALLOWED_IPS has its default."
	case s.server.TLS.File == "":
		return "TLS: none. " + closed
	case !s.outside.open:
		return "TLS: only inside the app. " + closed
	}
	state := s.outside.manager.State()
	return "TLS: " + string(state.Trust) + ", until " + state.Ends.UTC().Format(time.RFC3339) + ". " + shownAs(state)
}

// permitted tells who can connect from outside. It never shows a list.
func (s *supervisor) permitted() []string {
	if s.values.IsSet(settings.AllowedIPs) {
		return []string{"Only computers in ALLOWED_IPS can connect from outside."}
	}
	return []string{
		"ALLOWED_IPS is 0.0.0.0/0, so everybody with the password can connect from outside.",
		"To restrict it, set ALLOWED_IPS to the IPv4 addresses or ranges of your clients.",
	}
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
		s.outside.who, s.outside.open = tlsconfig.InternalOnly(), false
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
	bind := o.role != "" && canBind(state)
	if changed && o.open && o.role != "" && !bind {
		// Reload the rules together with the certificate.
		if err := s.server.Rules(r, s.permit(o.who, false)); err != nil {
			warn(message.OutsideClosed, err)
			return
		}
	} else if changed {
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
		if o.role != "" {
			if err := s.server.Rules(r, s.rules()); err != nil {
				warn(message.OutsideClosed, err)
				return
			}
		} else {
			r.Reload()
		}
		warn(message.CertificateKept, err)
		return
	}
	if changed {
		o.manager.Confirm()
	}
	if o.role != "" && !bind {
		s.say(message.ReplicaCertificate)
	}
	if !o.open || bind {
		who, err := state.Open(o.networks)
		if err == nil {
			err = s.server.Rules(r, s.permit(who, bind))
		}
		if err != nil {
			warn(message.OutsideClosed, err)
			return
		}
		o.who, o.open = who, true
	}
	s.say(message.CertificateNew, shownAs(state))
}

// shut ends the access from outside. If this fails, the next look tries again.
func (s *supervisor) shut(r *server.Running) {
	if s.outside.open && s.server.Rules(r, s.permit(tlsconfig.InternalOnly(), false)) == nil {
		s.outside.who, s.outside.open = tlsconfig.InternalOnly(), false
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
