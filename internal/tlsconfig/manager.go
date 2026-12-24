package tlsconfig

import (
	"context"
	"crypto/x509"
	"sync"
	"time"
)

// Files of the manager. Postgres reads the active one, and the others are on the
// volume.
const (
	selfSignedFile = "self-signed.pem"
	issuedFile     = "issued.pem"
	// trustedFile is empty. It tells that an authority gave a certificate before,
	// if the volume does not have that certificate any more.
	trustedFile = "trusted-before"
	activeFile  = "server.pem"
)

// Config describes the certificates of one database.
type Config struct {
	// Store keeps our own certificates between two starts. It is on the volume,
	// outside the database folder, and only this program can read it.
	Store *Folder
	// Active has the one file that Postgres reads. It is not on the volume.
	Active *Folder
	// Names are for our own certificate, and for the one of an authority.
	Names Names
	// Provided is the pair of the customer. If it exists, no other certificate
	// is ever in use. It never goes to the volume.
	Provided *Material
	// Issuer gets certificates from an authority. Without it, the certificate is
	// self-signed. Set it only if Names.Provable has no problem.
	Issuer Issuer
	// Roots are the authorities that clients know. Nil means those of the system.
	Roots *x509.CertPool
	// Now is the clock. Nil means the one of the system.
	Now func() time.Time
}

// State describes the certificate that Postgres must use now.
type State struct {
	// File has the certificate and the key.
	File        string
	Trust       Trust
	Fingerprint string
	Ends        time.Time
	// RenewAt is when Refresh gets a new certificate. It is zero for the pair of
	// the customer, because only the customer can renew it.
	RenewAt time.Time
	// New tells that the image just made a self-signed certificate. Clients with
	// a copy of an older one need the new one.
	New bool
	// Waiting tells that an authority must give a certificate, but did not do it
	// yet. Until then, the self-signed one is in use.
	Waiting bool
	// Downgrade tells why the last certificate of an authority is not usable, if
	// there was one. The self-signed one is then only for the pod: clients that
	// know a better one must not get it, so Open refuses.
	Downgrade error
	// Warning is a problem that does not stop TLS, for example a renewal that
	// failed. It is for an alert.
	Warning error

	material *Material
	// slot is empty for the pair of the customer.
	slot *slot
}

// Instructions tell the customer how a client verifies the server.
func (s State) Instructions() []string {
	if s.material == nil {
		return nil
	}
	return s.material.Instructions(s.Trust)
}

// Certificate returns the public part in PEM form.
func (s State) Certificate() []byte {
	if s.material == nil {
		return nil
	}
	return s.material.Certificate()
}

// Manager selects the certificate, renews it, and publishes it.
//
// The order is: Prepare before Postgres starts, then Refresh from time to time.
// If Refresh changed the certificate, Postgres must load it again. Then call
// Confirm if Postgres uses it, or Rollback if not.
type Manager struct {
	config Config
	// work permits one change at a time. It is a channel, so that a caller can
	// stop while it waits.
	work             chan struct{}
	selfSigned, made slot
	// before is the last certificate that Postgres used, until Confirm.
	before *State

	// reading protects only the state, so that a slow authority does not block
	// a status.
	reading sync.Mutex
	state   State
}

// slot is one of our certificates, with its place on the volume.
type slot struct {
	name     string
	material *Material
	// unsaved tells that the volume does not have it yet.
	unsaved bool
}

// New checks the configuration. It writes nothing.
func New(c Config) (*Manager, error) {
	if c.Store == nil || c.Active == nil {
		return nil, problem(ReasonSetup, "")
	}
	if c.Issuer != nil && c.Provided == nil {
		// The caller must check the port, because only the platform knows it.
		if err := c.Names.Provable(true); err != nil {
			return nil, err
		}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return &Manager{config: c, work: make(chan struct{}, 1), selfSigned: slot{name: selfSignedFile}, made: slot{name: issuedFile}}, nil
}

// State returns the current state. It never waits for an authority.
func (m *Manager) State() State {
	m.reading.Lock()
	defer m.reading.Unlock()
	return m.state
}

func (m *Manager) set(s State) {
	m.reading.Lock()
	defer m.reading.Unlock()
	m.state = s
}

// Prepare publishes a certificate before Postgres starts. It never asks an
// authority, so it cannot delay the start.
//
// An error means that there is no certificate. Then the database can only start
// with InternalOnly.
func (m *Manager) Prepare() (State, error) {
	m.work <- struct{}{}
	defer m.done()
	s, err := m.choose(context.Background(), false)
	if err != nil {
		return State{}, err
	}
	if err := m.config.Active.save(activeFile, s.material); err != nil {
		return State{}, err
	}
	m.before = nil
	m.set(s)
	return s, nil
}

func (m *Manager) done() { <-m.work }

// Refresh renews the certificate if it is time. The caller decides how often,
// and waits longer after each failure, because authorities have limits.
//
// "changed" means that Postgres must load the file again. After an error, the
// certificate from before stays in use. A failed renewal is only a warning in
// the state, because the certificate is still good.
func (m *Manager) Refresh(ctx context.Context) (s State, changed bool, err error) {
	select {
	case m.work <- struct{}{}:
		defer m.done()
	case <-ctx.Done():
		return m.State(), false, ctx.Err()
	}
	old := m.State()
	if old.material == nil {
		return old, false, problem(ReasonSetup, "there was no start")
	}
	if s, err = m.choose(ctx, true); err != nil {
		return old, false, err
	}
	if s.material.equal(old.material) {
		m.set(s)
		return s, false, nil
	}
	if err := m.config.Active.save(activeFile, s.material); err != nil {
		return old, false, err
	}
	// Without an answer to the last change, the older one is still the good one.
	if m.before == nil {
		m.before = &old
	}
	m.set(s)
	return s, true, nil
}

// Confirm tells that Postgres uses the new certificate.
func (m *Manager) Confirm() {
	m.work <- struct{}{}
	defer m.done()
	m.before = nil
}

// Rollback publishes the last certificate that Postgres used, and forgets the
// new one. The next Refresh can then ask the authority again.
func (m *Manager) Rollback() error {
	m.work <- struct{}{}
	defer m.done()
	if m.before == nil {
		return problem(ReasonMissing, "there is no earlier certificate")
	}
	back, refused := *m.before, m.State()
	if err := back.material.Valid(m.config.Now()); err != nil {
		return err
	}
	if err := m.config.Active.save(activeFile, back.material); err != nil {
		return err
	}
	m.before = nil
	m.set(back)
	if refused.slot == nil {
		// If not, the next Refresh would publish the refused pair again.
		m.config.Provided = back.material
		return nil
	}
	if refused.slot == back.slot {
		return m.keep(back.slot, back.material)
	}
	if back.Downgrade != nil {
		// The refused one replaced the only trace of the earlier one.
		if err := m.config.Store.mark(trustedFile); err != nil {
			return err
		}
	}
	refused.slot.material, refused.slot.unsaved = nil, false
	return m.config.Store.remove(refused.slot.name)
}

// choose selects the certificate: the one of the customer, then the one of an
// authority, then the self-signed one. Only with "ask" can it use the network.
func (m *Manager) choose(ctx context.Context, ask bool) (State, error) {
	now := m.config.Now()
	if p := m.config.Provided; p != nil {
		if err := p.Valid(now); err != nil {
			return State{}, err
		}
		return m.describe(p, nil, now), nil
	}
	var warning, downgrade error
	if m.config.Issuer != nil {
		var found *Material
		if found, now, warning = m.issued(ctx, ask, now); ctx.Err() != nil {
			return State{}, ctx.Err()
		}
		if found != nil {
			s := m.describe(found, &m.made, now)
			s.Warning = warning
			return s, nil
		}
		downgrade = m.lapsed(now)
	}
	own, created, trouble := m.own(now)
	if own == nil {
		return State{}, trouble
	}
	s := m.describe(own, &m.selfSigned, now)
	s.New, s.Waiting, s.Downgrade, s.Warning = created, m.config.Issuer != nil, downgrade, warning
	if warning == nil {
		s.Warning = trouble
	}
	return s, nil
}

func (m *Manager) describe(found *Material, from *slot, now time.Time) State {
	s := State{File: m.config.Active.Path(activeFile), Trust: found.Trust(m.config.Roots, now),
		Fingerprint: found.Fingerprint(), Ends: found.Ends(), material: found, slot: from}
	switch from {
	case &m.selfSigned:
		s.RenewAt = s.Ends.Add(-selfSignedRest)
	case &m.made:
		s.RenewAt = renewAt(found.chain[0])
	}
	return s
}

// issued returns the certificate of the authority, or nothing. A warning can
// come with both.
//
// An order can take minutes, and a new certificate can begin after its start. So
// the answer has the moment of the checks, and the caller must continue with it.
func (m *Manager) issued(ctx context.Context, ask bool, now time.Time) (*Material, time.Time, error) {
	old, warning := m.stored(&m.made, now)
	if old != nil && m.unusable(old, now) != nil {
		old = nil
	}
	if !ask || old != nil && now.Before(renewAt(old.chain[0])) {
		return old, now, warning
	}
	var fresh *Material
	chain, key, err := m.ask(ctx)
	now = m.config.Now()
	if err == nil {
		fresh, err = m.accept(chain, key, now)
	}
	if err != nil {
		if old != nil && m.unusable(old, now) != nil {
			old = nil
		}
		return old, now, err
	}
	return fresh, now, m.keep(&m.made, fresh)
}

// unusable tells why a certificate of an authority is not good at a moment.
func (m *Manager) unusable(c *Material, now time.Time) error {
	if err := c.Valid(now); err != nil {
		return err
	}
	switch {
	case !c.only(m.config.Names.asked()):
		return problem(ReasonOtherNames, "")
	case c.Trust(m.config.Roots, now) != TrustPublic:
		return problem(ReasonUntrusted, "")
	}
	return nil
}

// lapsed tells why the last certificate of an authority is not usable. Without
// an error, there never was one.
func (m *Manager) lapsed(now time.Time) error {
	last := m.made.material
	if last == nil {
		var err error
		last, err = m.config.Store.load(issuedFile, now)
		if is(err, ReasonMissing) {
			if _, trace := m.config.Store.load(trustedFile, now); is(trace, ReasonMissing) {
				return nil
			}
		}
		if err != nil {
			return err
		}
	}
	return m.unusable(last, now)
}

// ask orders a certificate for a new key. Nobody checked the answer yet.
func (m *Manager) ask(ctx context.Context) (chain, private []byte, err error) {
	key, err := generate()
	if err != nil {
		return nil, nil, err
	}
	r, err := request(m.config.Names.asked(), key)
	if err != nil {
		return nil, nil, err
	}
	chain, err = m.config.Issuer.Issue(ctx, r)
	switch {
	case ctx.Err() != nil:
		return nil, nil, ctx.Err()
	case err != nil:
		return nil, nil, &Problem{Reason: ReasonAuthority, Err: err}
	case len(chain) == 0:
		return nil, nil, &Problem{Reason: ReasonAuthority, Err: errNoAnswer}
	case len(chain) > largest:
		return nil, nil, &Problem{Reason: ReasonAuthority, Err: errSize}
	}
	private, err = encodeKey(key)
	return chain, private, err
}

// accept trusts nothing in the answer of an authority.
func (m *Manager) accept(chain, private []byte, now time.Time) (*Material, error) {
	fresh, err := Parse(chain, private, now)
	if err != nil {
		return nil, err
	}
	if err := m.unusable(fresh, now); err != nil {
		return nil, err
	}
	if !now.Before(renewAt(fresh.chain[0])) {
		// If not, each refresh would ask again.
		return nil, problem(ReasonAuthority, "the new certificate ends too soon")
	}
	return fresh, nil
}

// own returns the self-signed certificate. It makes a new one if the old one is
// missing, unsafe, near its end, or without one of the names.
func (m *Manager) own(now time.Time) (found *Material, created bool, warning error) {
	old, warning := m.stored(&m.selfSigned, now)
	if old != nil && old.covers(m.config.Names) && old.covers(inside) && now.Before(old.Ends().Add(-selfSignedRest)) {
		return old, false, warning
	}
	fresh, err := newSelfSigned(m.config.Names, now)
	if err != nil {
		return nil, false, err
	}
	if err := m.keep(&m.selfSigned, fresh); err != nil {
		warning = err
	}
	return fresh, true, warning
}

// stored returns the certificate of a slot if it is valid now. A file that is
// missing or too old is normal. A file that is not safe gives a warning.
func (m *Manager) stored(s *slot, now time.Time) (*Material, error) {
	if s.material == nil {
		found, err := m.config.Store.load(s.name, now)
		if err != nil {
			if is(err, ReasonFile) {
				return nil, err
			}
			return nil, nil
		}
		s.material = found
	}
	if s.material.Valid(now) != nil {
		return nil, nil
	}
	if s.unsaved {
		return s.material, m.keep(s, s.material)
	}
	return s.material, nil
}

// keep puts a certificate into a slot. If the volume does not accept it, it
// still works until the container stops, and the next call tries again.
func (m *Manager) keep(s *slot, found *Material) error {
	s.material = found
	err := m.config.Store.save(s.name, found)
	s.unsaved = err != nil
	return err
}

// renewAt follows the advice of Let's Encrypt: renew when a third of the life is
// left, or a half for a life of 10 days or less.
func renewAt(c *x509.Certificate) time.Time {
	life := c.NotAfter.Sub(c.NotBefore)
	rest := life / 3
	if life <= 10*24*time.Hour {
		rest = life / 2
	}
	return c.NotAfter.Add(-rest)
}
