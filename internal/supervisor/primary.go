package supervisor

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/internal/access"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/replica"
	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/settings"
	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

// primary sets the password only after proof of the role and the WAL limit.
func (s *supervisor) primary(ctx context.Context, r *server.Running, c *pgx.Conn) error {
	if s.admin != "" {
		admin, err := r.Connect(ctx, s.admin)
		if err != nil {
			return err
		}
		defer admin.Close(ctx)
		c = admin
	}
	if c == nil {
		return errors.New("no administrator can check the replication role")
	}
	o := &s.outside
	limit := s.server.SlotLimitMB
	if err := replica.Prepare(ctx, c, limit, o.open); err != nil {
		if errors.Is(err, replica.ErrConflict) && limit != 0 {
			s.say(message.ReplicaConflict)
			return nil
		}
		return err
	}
	if limit == 0 {
		return nil
	}
	if !o.open {
		s.say(message.ReplicaUnused)
		return nil
	}
	if err := access.SetPassword(ctx, c, replica.Name, s.values.Get(settings.ReplicaPassword)); err != nil {
		return err
	}
	o.role = replica.Name
	if !canBind(o.manager.State()) {
		s.say(message.ReplicaCertificate)
	}
	return nil
}

// Channel binding needs a digest for the signature of the server certificate.
func canBind(state tlsconfig.State) bool {
	b, _ := pem.Decode(state.Certificate())
	if b == nil {
		return false
	}
	cert, err := x509.ParseCertificate(b.Bytes)
	return err == nil && cert.SignatureAlgorithm != x509.PureEd25519 && cert.PublicKeyAlgorithm != x509.Ed25519
}
