package supervisor

import (
	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/settings"
)

// warnBackups warns at each start if the backups are off, not protected, or without
// the timeline history that a restore needs.
func (s *supervisor) warnBackups() {
	if s.backup == nil {
		s.say(message.BackupsOff)
		return
	}
	switch s.backup.Encryption() {
	case backup.NotEncrypted:
		var details []string
		if s.backup.PassphraseIsName() {
			details = append(details, missingSecret(s.values.Get(settings.BackupPassphrase)))
		}
		s.say(message.EncryptionOff, details...)
	case backup.EncryptedWithName:
		s.say(message.EncryptionKnown)
	}
	s.backup.WarnHistories()
}

// templateSecret is the name in our templates and guides, so it is no secret.
const templateSecret = "SECRET_" + settings.BackupPassphrase

// missingSecret explains a setting that has only the name of a secret. It repeats
// only the public name: a different value of this form can be a real passphrase.
// Then it says where the name is.
func missingSecret(value string) string {
	name := "the secret that bunny.jsonc names for this setting"
	if value == templateSecret {
		name = templateSecret + " when the CLI sent the settings"
	}
	return settings.BackupPassphrase + " has the name of a secret, and not its value. The file .env did not have " + name + "."
}
