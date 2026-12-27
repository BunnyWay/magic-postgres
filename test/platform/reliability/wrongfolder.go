package reliability

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"regexp"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

const (
	wrongFolder = "MP207"
	creates     = "MP202"
)

var otherVolume = object{"name": otherName, "mount": otherFolder, "size": volumeGB}

// volumeAt is the detail of a message that names the folder of a volume.
var volumeAt = regexp.MustCompile(`^\[magic\] - The volume is at (.+)\.\z`)

// wrongFolder has two apps with a volume at otherFolder. Only the second one also has a volume
// for the database. A deploy cannot move or add a volume, so each app gets its volumes at once.
func (d *Driver) wrongFolder(ctx context.Context) error {
	refused := func() error {
		status, err := d.planned(ctx)
		if err == nil && status == "active" {
			err = stop("the app with a volume only at " + otherFolder + " is ready")
		}
		return err
	}
	return d.parts(
		part{"Deploy one private app with a volume only at " + otherFolder, func() (map[string]string, error) {
			// The CLI can report an error, because the app never becomes ready. Then the app decides.
			sent := d.deployBare(ctx)
			if _, ok := errors.AsType[fatal](sent); ok || d.Book.Bare.State == Planned {
				return nil, sent
			}
			if err := d.Until(ctx, d.Time.Ready, "volume at "+otherFolder, func() (bool, error) {
				_, err := d.planned(ctx)
				return true, err
			}); err != nil {
				return nil, errors.Join(sent, err)
			}
			return map[string]string{"app": d.Book.Bare.ID, "volume": d.Book.Bare.Other}, nil
		}},
		part{"The image refuses this volume, and names its folder", func() (map[string]string, error) {
			only := message{r: d.Book.Bare, fact: "only_other", app: "with a volume only at " + otherFolder}
			facts, err := d.messages(ctx, "refusal with the folder "+otherFolder, func(facts map[string]string) error {
				if err := d.names(ctx, facts); err != nil {
					return err
				}
				return refused()
			}, only.no(creates), only.no(starts), only.no(volumeMissing), only.no(volumeUnclear), only.has(wrongFolder))
			if err == nil {
				facts["refused"] = wrongFolder
			}
			return facts, err
		}},
		part{"Deploy one private app with a volume for the database, and a second one at " + otherFolder, func() (map[string]string, error) {
			err := d.deploy(ctx, "", nil)
			os.RemoveAll(filepath.Join(d.dir, appDir))
			if err == nil {
				err = d.ready(ctx, database)
			}
			return map[string]string{"app": d.Book.App.ID, "volume": d.Book.App.Volume, "other_volume": d.Book.App.Other}, err
		}},
		part{"The app with two volumes starts without a message about a volume", func() (map[string]string, error) {
			both := message{r: d.Book.App, fact: "two_volumes", app: "with two volumes"}
			return d.messages(ctx, "start with two volumes", nil,
				both.no(wrongFolder), both.no(volumeMissing), both.no(volumeUnclear), both.has(starts))
		}},
		part{"Both apps are still the planned ones", func() (map[string]string, error) {
			return nil, d.Until(ctx, d.Time.Ready, "one ready app, and one that refuses", func() (bool, error) {
				if err := d.live(ctx); err != nil {
					return false, err
				}
				return true, refused()
			})
		}},
	)
}

// names wants the correct folder in each line about the place of the volume.
func (d *Driver) names(ctx context.Context, facts map[string]string) error {
	list, err := d.search(ctx, d.Book.Bare, "volume")
	if err != nil {
		return err
	}
	found := false
	for _, line := range list {
		if m := volumeAt.FindStringSubmatch(line.Text); m != nil {
			if m[1] != otherFolder {
				return stop("the refusal names a different folder than " + otherFolder)
			}
			found = true
		}
	}
	if !found {
		return platform.Plain("the refusal does not name the folder " + otherFolder)
	}
	facts["folder"] = otherFolder
	return nil
}

// planned proves the exact private app with a volume only at otherFolder. It returns its status.
// The image ends again and again, so at some moments no instance exists.
func (d *Driver) planned(ctx context.Context) (status string, err error) {
	r := d.Book.Bare
	status, _, show, err := d.shown(ctx, r, database)
	if err != nil {
		return "", err
	}
	if err := base.Proves(d.Book.Config.Region, show, ""); err != nil { // At some moments, it has no pod.
		return "", err
	}
	if _, err := d.NoEndpoint(ctx, r); err != nil {
		return "", err
	}
	list, text, err := d.Volumes(ctx, r)
	if err != nil {
		return "", err
	}
	if _, err := d.elsewhere(r, list, text); err != nil {
		return "", err
	}
	return status, d.Save()
}

// elsewhere proves the volume at otherFolder, and returns the list of the volumes without it.
// Only the app that runs always has it attached.
func (d *Driver) elsewhere(r *Resource, list []base.Volume, text []byte) (rest []byte, err error) {
	var raw []jsontext.Value
	if json.Unmarshal(text, &raw) != nil || len(raw) != len(list) {
		return nil, platform.Plain("the list of the volumes does not have the known form")
	}
	for i, v := range list {
		if v.Name != otherName {
			continue
		}
		if v.Attached == nil || *v.Attached != 1 && r != d.Book.Bare || v.Size != volumeGB || len(v.Mounts) != 1 || v.Mounts[0].Container != database || v.Mounts[0].Folder != otherFolder {
			break
		}
		if err := base.Holds(d.Book.Config.Region, v.Instances); err != nil {
			return nil, err
		}
		r.Other = v.ID
		return json.Marshal(append(raw[:i:i], raw[i+1:]...))
	}
	return nil, platform.Plain("the volume " + otherName + " is not there as planned, at " + otherFolder)
}
