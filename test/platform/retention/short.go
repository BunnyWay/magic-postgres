package retention

import (
	"context"
	"net/http"

	"github.com/BunnyWay/magic-postgres/test/platform/checks/gotest"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/history"
)

// These are short names for the shared checks. The tool recoveryguard still uses them, and also
// the two functions below. They go away when it uses the shared checks itself.
type (
	Fixture   = history.Fixture
	Selection = history.Selection
)

const VolumeKey = history.VolumeKey

var (
	MomentNames = history.MomentNames
	Example     = history.Example
	Load        = history.Load
	GoTest      = gotest.Run
)

// SendVolume lends the volume of the database to the zone, until the app has it.
func (z *Zone) SendVolume(ctx context.Context, data []byte) error {
	_, err := z.Do(ctx, http.StatusOK, http.MethodPut, VolumeKey, nil, data)
	return err
}

// RemoveVolume removes it again.
func (z *Zone) RemoveVolume(ctx context.Context) error {
	_, err := z.Do(ctx, http.StatusNoContent, http.MethodDelete, VolumeKey, nil, nil)
	return err
}
