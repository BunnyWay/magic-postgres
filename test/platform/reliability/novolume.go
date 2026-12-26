package reliability

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

const (
	volumeMissing = "MP206"
	volumeUnclear = "MP223"
)

// bareSettings returns bunny.jsonc of the app without a volume. All other settings are the
// ones of the app with a volume.
func (l *Ledger) bareSettings() ([]byte, []string, error) {
	text, err := File(l.Bare.Name, object{database: object{"image": l.Config.Image, "registry": l.Config.Registry, "endpoints": []string{},
		"env": map[string]string{"POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD", "BACKUPS": "off"}}})
	return text, []string{"SECRET_POSTGRES_PASSWORD"}, err
}

// noVolume compares the logs of two apps. Only the volume is different.
func (d *Driver) noVolume(ctx context.Context) error {
	bared := func() error {
		pod, err := d.bare(ctx, d.book.Bare, database)
		if err == nil {
			_, err = d.noEndpoint(ctx, d.book.Bare)
		}
		if err != nil {
			return err
		}
		d.book.Bare.Pod = pod
		return d.save()
	}
	return d.parts(
		part{"Deploy one private app with a volume", func() (map[string]string, error) {
			err := d.deploy(ctx, "", nil)
			os.RemoveAll(filepath.Join(d.dir, appDir))
			return map[string]string{"app": d.book.App.ID, "volume": d.book.App.Volume}, err
		}},
		part{"Deploy one private app without a volume", func() (map[string]string, error) {
			settings, names, err := d.book.bareSettings()
			if err != nil {
				return nil, err
			}
			defer os.RemoveAll(filepath.Join(d.dir, bareDir))
			if err := d.private(bareDir, settings, names, nil); err != nil {
				return nil, err
			}
			if err := d.create(ctx, d.book.Bare, bareDir, d.deployArgs(database)); err != nil {
				return nil, err
			}
			return map[string]string{"app": d.book.Bare.ID, "volumes": "0"},
				d.until(ctx, d.Time.Ready, "ready app without a volume", func() (bool, error) { return true, bared() })
		}},
		part{"Both apps start, and only the app without a volume warns", func() (map[string]string, error) { return d.warnings(ctx) }},
		part{"Both apps are still the planned ones", func() (map[string]string, error) {
			return nil, d.until(ctx, d.Time.Ready, "two ready apps", func() (bool, error) {
				if err := d.live(ctx); err != nil {
					return false, err
				}
				return true, bared()
			})
		}},
	)
}

// warnings needs several good looks one after the other, because a line can be late.
func (d *Driver) warnings(ctx context.Context) (map[string]string, error) {
	facts, looks := map[string]string{}, 0
	return facts, d.until(ctx, d.Time.Ready, "start of both apps with the correct warnings", func() (bool, error) {
		last := looks
		looks = 0 // A failed look proves nothing.
		for _, x := range []struct {
			r          *Resource
			name, code string
			want       bool
		}{
			{d.book.App, "with", volumeMissing, false}, {d.book.App, "with", volumeUnclear, false}, {d.book.App, "with", starts, true},
			{d.book.Bare, "without", volumeMissing, true}, {d.book.Bare, "without", starts, true},
		} {
			n, err := d.says(ctx, x.r, x.code)
			if err != nil {
				return false, err
			}
			facts[x.name+"_volume_"+x.code] = strconv.Itoa(n)
			if n > 0 && !x.want {
				return false, stop("the app " + x.name + " a volume shows " + x.code)
			}
			if n == 0 && x.want {
				return false, platform.Plain("the app " + x.name + " a volume does not show " + x.code)
			}
		}
		looks = last + 1
		return looks >= d.Time.Looks, nil
	})
}

// says counts the messages with this code in the log of one app, since the start of the run.
func (d *Driver) says(ctx context.Context, r *Resource, code string) (int, error) {
	from, until := d.book.Began.UTC().Truncate(time.Millisecond), time.Now().UTC().Truncate(time.Millisecond)
	args := []string{"api", "GET", fmt.Sprintf("/mc/apps/%s/logs?search=%s&limit=%d&from=%s&to=%s", r.ID, code, logLimit, from.Format(logTime), until.Format(logTime)),
		"--profile", d.book.Config.Profile, "--output", "json"}
	reply, err := d.call(ctx, emptyDir, d.Time.Call, args, strings.Join(args, " "))
	if err != nil {
		return 0, err
	}
	list, _, err := findLines(reply.Out, code, from, until)
	if err != nil || reply.Code != 0 {
		return 0, platform.Plain("log " + code + ": the answer does not have the known form")
	}
	return len(list), nil
}
