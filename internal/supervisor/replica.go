package supervisor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/replica"
	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/settings"
	"github.com/BunnyWay/magic-postgres/internal/start"
)

const (
	// askAgain is the time between two tries to reach the primary.
	askAgain = 5 * time.Second
	// copyReport is the time between two messages of a copy.
	copyReport = 30 * time.Second
	// oldConnection is how long the primary can keep the connection of a replica
	// that disappeared. Its wal_sender_timeout is 60 seconds.
	oldConnection = 90 * time.Second
)

// errCopyStopped means that somebody stopped the container during the copy.
var errCopyStopped = errors.New("the container stopped during the copy of the primary")

// replicaSettings has the problems of the settings that have their own message.
// The message of a restore needs the name of the setting too.
var replicaSettings = []struct {
	text    string
	m       message.Message
	explain bool
}{
	{settings.ReplicaBackups, message.ReplicaBackups, false},
	{settings.ReplicaRestore(settings.RestoreFrom), message.ReplicaRestore, true},
	{settings.ReplicaRestore(settings.RestoreTo), message.ReplicaRestore, true},
	{settings.ReplicaRestore(settings.RestoreApproval), message.ReplicaRestore, true},
	{settings.ReplicaNoPassword, message.ReplicaNoPassword, false},
}

// follow prepares the volume of a replica, and proves its standby state. It
// never creates a database, sets a password, or reads the record of a restore:
// the copy of a restored primary has this record too.
//
// seed makes a new copy. rest tells that an earlier one did not end.
func (s *supervisor) follow(ctx context.Context, major string, seed, rest bool) error {
	home := s.data
	primary := replica.NewPrimary(s.values.Get(settings.ReplicaOf), s.values.Get(settings.ReplicaPassword))
	s.follower = &replicaWatch{supervisor: s, primary: primary, home: home}
	s.server.Standby = &server.Standby{Connection: primary.Connection(), Slot: replica.Name}
	if !seed {
		if err := s.follower.meet(ctx, major); err != nil {
			return err
		}
	}
	if err := primary.StorePassword(s.server); err != nil {
		return because(message.StartFailed, err)
	}
	if seed {
		// A wrong configuration must not appear after a long copy.
		if err := s.server.Check(ctx, ""); err != nil {
			return because(message.ConfigurationWrong, err)
		}
		if err := s.seed(ctx, primary, home, major, rest); err != nil {
			return err
		}
		copied, err := replica.Prove(ctx, s.server, home, major)
		if err != nil {
			return because(message.ReplicaCopyFailed, err)
		}
		s.follower.systemID = copied.SystemID
	}
	s.data = replica.Data(home)
	if err := s.server.Check(ctx, s.data); err != nil {
		return because(message.ConfigurationWrong, err)
	}
	if err := s.explain(ctx, nil); err != nil {
		return err
	}
	if err := s.server.Adopt(s.data); err != nil {
		return because(message.StartFailed, err)
	}
	return nil
}

// seed copies the primary to a volume without a database. Only a primary that
// answers is a reason to delete the rest of an earlier copy.
func (s *supervisor) seed(ctx context.Context, primary replica.Primary, home, major string, rest bool) error {
	id, err := s.reach(ctx, primary, rest)
	if err != nil {
		return err
	}
	if rest {
		s.say(message.ReplicaCopying, "The image first deletes the rest of a copy that did not end.")
		if err := replica.Discard(home, major); err != nil {
			return because(message.ReplicaCopyFailed, err)
		}
	} else {
		s.say(message.ReplicaCopying)
	}
	begin := time.Now()
	err = primary.Copy(ctx, s.server, home, major, id, copyReport, func(done, total int64) {
		text := "The size of the copy is not known yet."
		if total > 0 {
			text = fmt.Sprintf("The volume has %d of about %d MB.", done>>20, total>>20)
		}
		s.say(message.ReplicaCopyContinues, text)
	})
	switch {
	case err != nil && ctx.Err() != nil:
		return errCopyStopped
	case errors.Is(err, syscall.ENOSPC):
		return s.tooSmall(err)
	case err != nil:
		return because(message.ReplicaCopyFailed, err)
	}
	s.say(message.ReplicaCopied, "The copy needed "+time.Since(begin).Round(time.Second).String()+".")
	return nil
}

// tooSmall names the size of the volume.
func (s *supervisor) tooSmall(err error) error {
	folder := s.volume
	if folder == "" {
		folder = root
	}
	size := "The size of the volume is not known."
	if n, err := start.Size(folder); err == nil {
		size = fmt.Sprintf("The volume has %d MB.", n>>20)
	}
	return &problem{message.ReplicaNoSpace, append([]string{size}, strings.Split(strings.TrimSpace(err.Error()), "\n")...)}
}

// reach waits for the primary. The log has each new reason one time. After a copy
// that did not end, the primary can still have its connection.
func (s *supervisor) reach(ctx context.Context, primary replica.Primary, rest bool) (systemID uint64, err error) {
	var used time.Time
	for said := ""; ; {
		systemID, err := primary.Claim(ctx)
		switch {
		case err == nil:
			return systemID, nil
		case ctx.Err() != nil:
			return 0, ctx.Err()
		case errors.Is(err, replica.ErrInUse):
			if used.IsZero() {
				used = time.Now()
			}
			if !rest || time.Since(used) > oldConnection {
				return 0, &problem{message: message.ReplicaInUse}
			}
		}
		if why := replica.Reason(err); why != said {
			said = why
			s.say(message.ReplicaWaits, why)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(askAgain):
		}
	}
}

// mismatch explains why the volume does not fit the settings.
func (s *supervisor) mismatch(volume start.Volume) string {
	switch {
	case !s.replica:
		return "The volume has a replica, but REPLICA_OF has no value. The image never makes a primary from a replica."
	case volume == start.HasData:
		return "The volume has a database that is not a replica."
	}
	return "The volume has the rest of a restore."
}

// openReplica does the work of open for a replica. It writes nothing.
func (s *supervisor) openReplica(ctx context.Context, r *server.Running) error {
	c, err := r.Connect(ctx, s.values.Get(settings.User))
	if err != nil {
		return because(message.StartFailed, err)
	}
	defer c.Close(ctx)
	if err := s.prove(ctx, r); err != nil {
		return because(message.StartFailed, err)
	}
	extensions, err := server.Extensions(ctx, c)
	if err != nil {
		return because(message.StartFailed, err)
	}
	s.operations.extensions(extensions)
	if err := s.server.Open(ctx, r, c, s.rules()); err != nil {
		return because(message.StartFailed, err)
	}
	s.say(message.ReplicaReady, "Postgres "+s.version, "The primary is "+s.values.Get(settings.ReplicaOf)+".", s.tls(),
		"Extensions: "+extensions+", and the standard Postgres set.")
	s.sayOutside()
	return nil
}

// receiverLog reports a slot conflict once. Only the WAL receiver gets this
// error. The log never decides which replica can use the slot.
type receiverLog struct {
	*supervisor
	tail []byte
	said bool
}

func (l *receiverLog) Write(p []byte) (int, error) {
	const busy = `could not start WAL streaming: ERROR:  replication slot "` + replica.Name + `" is active for PID `
	if l.said {
		return len(p), nil
	}
	// A read from the log pipe can split the error at any byte.
	l.tail = append(l.tail, p...)
	if bytes.Contains(l.tail, []byte(busy)) {
		l.said = true
		l.tail = nil
		l.say(message.ReplicaDisplaced)
	} else if len(l.tail) > len(busy) {
		copy(l.tail, l.tail[len(l.tail)-len(busy):])
		l.tail = l.tail[:len(busy)]
	}
	return len(p), nil
}
