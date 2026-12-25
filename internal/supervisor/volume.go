package supervisor

import (
	"errors"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/start"
)

// attach finds the volume of the customer, and reserves it. "wrong" is a volume
// that a new database cannot use.
func (s *supervisor) attach(mounts, root string, size func(string) (int64, error)) (wrong string, err error) {
	folder, wrong, unclear := start.Mounts(mounts, root, s.data, size)
	s.volume = folder
	if folder == "" {
		return wrong, nil
	}
	if unclear != "" {
		s.say(message.VolumeUnclear, unclear)
	}
	if err := start.Lock(folder); errors.Is(err, start.ErrInUse) {
		return "", &problem{message: message.VolumeInUse}
	} else if err != nil {
		return "", because(message.VolumeUnreadable, err)
	}
	return wrong, nil
}

// warnNoVolume is for a database that is complete, but goes away with the container.
func (s *supervisor) warnNoVolume() {
	if s.volume == "" {
		s.say(message.NoVolume)
	}
}
