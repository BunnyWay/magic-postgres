// Package replica checks a read-only replica in a separate app on Magic Containers.
package replica

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

const volume = "postgres-data"

// Config has no secrets. Each app has its own ledger.
type Config struct {
	Repo     string     `json:"-"`
	Profile  string     `json:"profile"`
	Registry string     `json:"registry"`
	Image    string     `json:"image"`
	Region   base.Place `json:"region"`
	Primary  bool       `json:"primary"`
}

func (c Config) Account() string { return c.Profile }

func (c Config) Parts() base.Parts {
	return base.Parts{App: "db", Zone: c.Primary, Volume: volume, Region: c.Region}
}

func (c Config) Check() error {
	if !platform.IsWord(c.Profile) || !platform.IsWord(c.Registry) || (platform.Spec{Image: c.Image}).Digest() == "" || c.Region == "" {
		return platform.Plain("each app needs a profile, registry, region and image with a digest")
	}
	return c.Region.Check()
}

func (c Config) target(r base.Resource) platform.Target {
	return platform.Target{Profile: c.Profile, App: r.ID, Name: r.Name, Region: c.Region.Code(),
		Containers: []platform.TargetContainer{{Name: platform.Container, Image: c.Image, Registry: c.Registry}},
		Volume:     platform.TargetVolume{Name: volume, ID: r.Volume, GB: 1}}
}

type app struct {
	*base.Session[Config]
	// mapping is the ID of the endpoint.
	host, mapping, primary, allowed string
	readerPassword                  string
}

type driver struct {
	cli     base.CLI
	class   string
	timing  base.Timing
	log     func(string)
	client  func(context.Context, string, string, string, string) base.Reply
	elapsed func(time.Time) time.Duration
}

func (d driver) open(dir string, l *base.Ledger[Config]) *app {
	a := &app{Session: &base.Session[Config]{Book: l, Class: d.class, Time: d.timing, Shape: base.Recorded}}
	a.Runner = base.Runner{Dir: dir, CLI: d.cli, Log: d.log, Permit: a.permit}
	return a
}

func (d driver) reserve(root string, c Config) (*app, error) {
	if err := c.Check(); err != nil {
		return nil, err
	}
	dir, l, err := base.Reserve(root, c, d.class)
	if err != nil {
		return nil, err
	}
	return d.open(dir, l), nil
}

func (d driver) cleanup(ctx context.Context, root string) error {
	if err := base.SafeRoot(root, d.class); err != nil {
		return err
	}
	all, err := base.Runs[Config](root, nil)
	for dir, l := range all {
		if !l.Closed {
			err = errors.Join(err, d.open(dir, l).Cleanup(ctx))
		}
	}
	return err
}

func (c Config) settings(name string, env, secrets map[string]string) ([]byte, error) {
	for key := range secrets {
		env[strings.TrimPrefix(key, "SECRET_")] = key
	}
	type object = map[string]any
	db := object{
		"image": c.Image, "env": env,
		"volumes":   []object{{"name": volume, "mount": "/var/lib/postgresql", "size": 1}},
		"endpoints": []object{{"type": "anycast", "ports": []object{{"public": 5432, "container": 5432}}}},
	}
	if c.Registry != "" {
		db["registry"] = c.Registry
	}
	return base.Settings(name, c.Region, object{"db": db})
}

func (a *app) deploy(ctx context.Context, env map[string]string, secrets map[string]string) error {
	c := a.Book.Config
	settings, err := c.settings(a.Book.App.Name, env, secrets)
	if err != nil {
		return err
	}
	if err := a.Private(base.AppDir, settings, slices.Sorted(maps.Keys(secrets)), secrets); err != nil {
		return err
	}
	if err := a.Create(ctx, a.Book.App, base.AppDir, a.args(deploy)); err != nil {
		return err
	}
	return a.observe(ctx, "")
}

// After a setting changes, wait for the new pod on the same volume.
func (a *app) observe(ctx context.Context, old string) error {
	r := a.Book.App
	return a.Until(ctx, a.Time.Ready, "one app with its endpoint and volume", func() (bool, error) {
		if there, err := a.Find(ctx, r); err != nil || !there {
			return false, err
		}
		if err := a.endpoint(ctx); err != nil {
			return false, err
		}
		if err := a.Exact(ctx, r, []byte("[]"), a.Book.Config.target, nil); err != nil {
			return false, err
		}
		if r.Pod == old {
			return false, nil
		}
		show, err := a.Read(ctx, platform.ShowApp, r)
		if err != nil {
			return false, err
		}
		return true, base.Proves(a.Book.Config.Region, show.Out, r.Pod)
	})
}

func (a *app) change(ctx context.Context, s step) error {
	old := a.Book.App.Pod
	if err := a.Change(ctx, base.EmptyDir, a.Time.Change, a.args(s)); err != nil {
		return err
	}
	return a.observe(ctx, old)
}

const blocked = "192.0.2.1"

func (a *app) startPrimary(ctx context.Context, secret string, restrict bool) error {
	endpoint, key, err := a.NewZone(ctx)
	if err != nil {
		return err
	}
	env := map[string]string{"S3_BUCKET": a.Book.Zone.Name, "S3_ENDPOINT": endpoint, "BACKUPS": "on"}
	if restrict {
		env["ALLOWED_IPS"] = blocked
	}
	if err := a.deploy(ctx, env, map[string]string{"SECRET_POSTGRES_PASSWORD": "", "SECRET_S3_SECRET_KEY": key, "SECRET_BACKUP_PASSPHRASE": ""}); err != nil {
		return err
	}
	if err := a.waitCode(ctx, "MP308", 0); err != nil {
		return err
	}
	a.Hide(secret)
	file := filepath.Join(a.Dir, base.AppDir, "changed.env")
	if err := base.WriteFile(file, []byte("REPLICA_PASSWORD="+secret)); err != nil {
		return err
	}
	defer os.Remove(file)
	return a.change(ctx, password)
}

func replicaEnv(host, secret string) (env, secrets map[string]string) {
	return map[string]string{"REPLICA_OF": host}, map[string]string{"SECRET_REPLICA_PASSWORD": secret}
}

func (a *app) startReplica(ctx context.Context, p *app, secret string) error {
	a.primary = p.host
	env, secrets := replicaEnv(p.host, secret)
	if err := a.deploy(ctx, env, secrets); err != nil {
		return err
	}
	if a.host == p.host || a.Book.App.Volume == p.Book.App.Volume || a.Book.App.ID == p.Book.App.ID {
		return base.Stop("the replica needs a separate app, endpoint and volume")
	}
	return nil
}
