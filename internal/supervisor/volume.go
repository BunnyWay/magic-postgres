package supervisor

import (
	"errors"
	"os"
	"strings"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/start"
)

// attach finds the volume of the customer, and reserves it. "wrong" has the
// volumes that a new database cannot use.
func (s *supervisor) attach(mounts, root string, size func(string) (int64, error)) (wrong []string, err error) {
	folder, inside, unclear := start.Mounts(mounts, root, s.data, size)
	s.volume = folder
	if inside != "" {
		wrong = []string{inside}
	}
	var certain, possible []string
	if folder == "" || unclear != "" {
		certain, possible = start.Elsewhere(mounts, root, s.data, size, start.IsFolder)
	}
	for _, mount := range certain {
		// Docker with gVisor has the same form, but not the ID of an app. If the
		// volume at the root is not clear, nobody knows if this one is wrong.
		if s.app != "" && folder == "" && start.ForDatabase(os.DirFS(mount), strings.TrimPrefix(s.data, root+"/")) {
			wrong = append(wrong, mount)
		} else {
			possible = append(possible, mount)
		}
	}
	for _, mount := range possible {
		s.unused = append(s.unused, "The folder "+mount+" can be a volume. The database does not use it.")
	}
	if folder == "" {
		for _, mount := range wrong {
			s.unused = append(s.unused, "The volume is at "+mount+". The database does not use it.")
		}
		return wrong, nil
	}
	if unclear != "" {
		s.say(message.VolumeUnclear, append([]string{unclear}, s.unused...)...)
	}
	if err := start.Lock(folder); errors.Is(err, start.ErrInUse) {
		return nil, &problem{message: message.VolumeInUse}
	} else if err != nil {
		return nil, because(message.VolumeUnreadable, err)
	}
	return wrong, nil
}

// warnNoVolume is for a database that is complete, but goes away with the container.
func (s *supervisor) warnNoVolume() {
	if s.volume == "" {
		s.say(message.NoVolume, s.unused...)
	}
}
