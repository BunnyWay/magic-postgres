package backup

import "context"

// Encryption is how the own backups are encrypted.
type Encryption int

const (
	// EncryptionUnknown is the zero value: nobody looked at the place yet.
	EncryptionUnknown Encryption = iota
	NotEncrypted
	Encrypted
	// EncryptedWithName means that an older image used the name of a secret as the
	// passphrase. Everybody can know this name.
	EncryptedWithName
)

// Encryption returns what is active. If the setting has only the name of a
// secret, Look finds the answer.
func (s *Service) Encryption() Encryption { return s.encryption }

// PassphraseIsName tells if the setting has only the name of a secret.
func (s *Service) PassphraseIsName() bool { return s.name != "" }

// open looks at a place, and finds its passphrase. Only for the name of a secret,
// there are two: older images encrypted with the name, and this one does not
// encrypt. Only a place that opens with the name keeps it. Every other failure
// stays a failure, because it does not tell which passphrase is correct.
//
// After an answer, c and its file have the passphrase of the place.
func (s *Service) open(c *Config, file string, look func() Repository) (r Repository, err error) {
	candidates := []Secret{c.Passphrase}
	if s.name != "" {
		candidates = []Secret{s.name, ""}
	}
	for _, c.Passphrase = range candidates {
		if err := c.Write(file, s.group); err != nil {
			return Repository{}, err
		}
		if r = look(); r.State != Unknown || r.Failure != FailurePassphrase {
			break
		}
	}
	// An empty place opens with everything. The name must not encrypt it.
	if s.name != "" && r.State == Empty {
		c.Passphrase = ""
		return r, c.Write(file, s.group)
	}
	return r, nil
}

// lookOwn looks at the own place one time.
func (s *Service) lookOwn(ctx context.Context, want Want) (Repository, error) {
	r, err := s.open(&s.config, s.tool.Config, func() Repository { return s.tool.identify(ctx, want) })
	s.empty = err == nil && r.State == Empty
	switch {
	case err != nil || r.State == Unknown:
		s.encryption = EncryptionUnknown
	case s.config.Passphrase == "":
		s.encryption = NotEncrypted
	case s.name != "":
		s.encryption = EncryptedWithName
	default:
		s.encryption = Encrypted
	}
	return r, err
}
