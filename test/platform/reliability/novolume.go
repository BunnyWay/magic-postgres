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

// bareSettings returns bunny.jsonc of the app without a volume for the database. All other
// settings are the ones of the app with it.
func bareSettings(l *Ledger) ([]byte, []string, error) {
	db := object{"image": l.Config.Image, "registry": l.Config.Registry, "endpoints": []string{},
		"env": map[string]string{"POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD", "BACKUPS": "off"}}
	if l.Config.Track == WrongFolder {
		db["volumes"] = []object{otherVolume}
	}
	text, err := File(l.Bare.Name, l.Config.Region, object{database: db})
	return text, []string{"SECRET_POSTGRES_PASSWORD"}, err
}

func (d *Driver) deployBare(ctx context.Context) error {
	settings, names, err := bareSettings(d.Book)
	if err != nil {
		return err
	}
	defer os.RemoveAll(filepath.Join(d.dir, bareDir))
	if err := d.Private(bareDir, settings, names, nil); err != nil {
		return err
	}
	return d.Create(ctx, d.Book.Bare, bareDir, d.deployArgs(database))
}

// noVolume compares the logs of two apps. Only the volume is different.
func (d *Driver) noVolume(ctx context.Context) error {
	bared := func() error {
		pod, err := d.bare(ctx, d.Book.Bare, database)
		if err == nil {
			_, err = d.NoEndpoint(ctx, d.Book.Bare)
		}
		if err != nil {
			return err
		}
		d.Book.Bare.Pod = pod
		return d.Save()
	}
	return d.parts(
		part{"Deploy one private app with a volume", func() (map[string]string, error) {
			err := d.deploy(ctx, "", nil)
			os.RemoveAll(filepath.Join(d.dir, appDir))
			return map[string]string{"app": d.Book.App.ID, "volume": d.Book.App.Volume}, err
		}},
		part{"Deploy one private app without a volume", func() (map[string]string, error) {
			if err := d.deployBare(ctx); err != nil {
				return nil, err
			}
			return map[string]string{"app": d.Book.Bare.ID, "volumes": "0"},
				d.Until(ctx, d.Time.Ready, "ready app without a volume", func() (bool, error) { return true, bared() })
		}},
		part{"Both apps start, and only the app without a volume warns", func() (map[string]string, error) { return d.warnings(ctx) }},
		part{"Both apps are still the planned ones", func() (map[string]string, error) {
			return nil, d.Until(ctx, d.Time.Ready, "two ready apps", func() (bool, error) {
				if err := d.live(ctx); err != nil {
					return false, err
				}
				return true, bared()
			})
		}},
	)
}

// message is a code that the log of an app must have, or must not have.
type message struct {
	r         *Resource
	fact, app string // The app in the name of a fact, and in an error.
	code      string
	want      bool
}

func (d *Driver) warnings(ctx context.Context) (map[string]string, error) {
	with, without := message{d.Book.App, "with_volume", "with a volume", "", false}, message{d.Book.Bare, "without_volume", "without a volume", "", false}
	return d.messages(ctx, "start of both apps with the correct warnings", nil,
		with.no(volumeMissing), with.no(volumeUnclear), with.has(starts), without.has(volumeMissing), without.has(starts))
}

func (m message) has(code string) message { m.code, m.want = code, true; return m }
func (m message) no(code string) message  { m.code, m.want = code, false; return m }

// messages needs several good looks one after the other, because a line can be late. more is
// a part of each look.
func (d *Driver) messages(ctx context.Context, what string, more func(facts map[string]string) error, list ...message) (map[string]string, error) {
	facts, looks := map[string]string{}, 0
	return facts, d.Until(ctx, d.Time.Ready, what, func() (bool, error) {
		last := looks
		looks = 0 // A failed look proves nothing.
		for _, x := range list {
			n, err := d.says(ctx, x.r, x.code)
			if err != nil {
				return false, err
			}
			facts[x.fact+"_"+x.code] = strconv.Itoa(n)
			if n > 0 && !x.want {
				return false, stop("the app " + x.app + " shows " + x.code)
			}
			if n == 0 && x.want {
				return false, platform.Plain("the app " + x.app + " does not show " + x.code)
			}
		}
		if more != nil {
			if err := more(facts); err != nil {
				return false, err
			}
		}
		looks = last + 1
		return looks >= d.Time.Looks, nil
	})
}

// says counts the messages with this code in the log of one app, since the start of the run.
func (d *Driver) says(ctx context.Context, r *Resource, code string) (int, error) {
	list, err := d.search(ctx, r, code)
	return len(list), err
}

// search returns the lines with this word in the log of one app, since the start of the run.
func (d *Driver) search(ctx context.Context, r *Resource, word string) ([]Line, error) {
	from, until := d.Book.Began.UTC().Truncate(time.Millisecond), time.Now().UTC().Truncate(time.Millisecond)
	args := []string{"api", "GET", fmt.Sprintf("/mc/apps/%s/logs?search=%s&limit=%d&from=%s&to=%s", r.ID, word, logLimit, from.Format(logTime), until.Format(logTime)),
		"--profile", d.Book.Config.Profile, "--output", "json"}
	reply, err := d.Call(ctx, emptyDir, d.Time.Call, args, strings.Join(args, " "))
	if err != nil {
		return nil, err
	}
	list, _, err := findLines(reply.Out, word, from, until)
	if err != nil || reply.Code != 0 {
		return nil, platform.Plain("log " + word + ": the answer does not have the known form")
	}
	return list, nil
}
