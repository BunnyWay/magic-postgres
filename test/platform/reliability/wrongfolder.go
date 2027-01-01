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

// The details that name the folder of a volume. The second one is for a volume that is perhaps not
// for a database.
var (
	volumeAt  = regexp.MustCompile(`^\[magic\] - The volume is at (.+)\.\z`)
	volumeCan = regexp.MustCompile(`^\[magic\] - The folder (.+) can be a volume\. The database does not use it\.\z`)
)

// The marks of a volume that the command of its container filled. The image writes neither of them.
const (
	hasDatabase = "VolumeHasDatabase"
	hasFiles    = "VolumeHasFiles"
)

// fills has what a container does before the image starts, because the platform cannot attach a
// used volume to a new app. The platform starts a refused container again, so each one can repeat.
var fills = map[Case]string{
	WithDatabase: `set -e; cd ` + otherFolder + `; if [ ! -e 19/docker ]; then rm -rf new; install -d -o postgres -g postgres -m 700 new; ` +
		`gosu postgres initdb -D ` + otherFolder + `/new >/dev/null 2>&1; mkdir -p 19; mv new 19/docker; fi; ` +
		`pg_controldata -D 19/docker | grep -q "shut down"; cd /; echo ` + hasDatabase,
	WithFiles: `set -e; mkdir -p ` + otherFolder + `/conf; echo "key = value" >` + otherFolder + `/conf/site.conf; echo ` + hasFiles,
}

// deployOther deploys the app with a volume only at otherFolder.
func (d *Driver) deployOther(ctx context.Context) part {
	return part{"Deploy one private app with a volume only at " + otherFolder, func() (map[string]string, error) {
		// The CLI can report an error, because a refused app never becomes ready. Then the app decides.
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
	}}
}

// refused proves the planned app, and that it is not active. The platform can show active for more than
// a minute after the container ended. So active is no good look, but only an app that stays active fails.
func (d *Driver) refused(ctx context.Context) error {
	status, err := d.planned(ctx)
	if err == nil && status == "active" {
		err = platform.Plain("the app with a volume only at " + otherFolder + " is active")
	}
	return err
}

// refusal wants MP207 with the folder, and no database. more are other messages of the log.
func (d *Driver) refusal(ctx context.Context, more ...message) (map[string]string, error) {
	only := d.onlyOther()
	facts, err := d.messages(ctx, "refusal with the folder "+otherFolder, func(facts map[string]string) error {
		if err := d.names(ctx, volumeAt, facts); err != nil {
			return err
		}
		return d.refused(ctx)
	}, append([]message{only.no(creates), only.no(starts), only.no(volumeMissing), only.no(volumeUnclear), only.has(wrongFolder)}, more...)...)
	if err == nil {
		facts["refused"] = wrongFolder
	}
	return facts, err
}

func (d *Driver) onlyOther() message {
	return message{r: d.Book.Bare, fact: "only_other", app: "with a volume only at " + otherFolder}
}

// filledFolder has one app. Its volume at otherFolder has a database, or other files.
func (d *Driver) filledFolder(ctx context.Context) error {
	if d.Book.Config.Case == WithDatabase {
		return d.parts(d.deployOther(ctx),
			part{"The image refuses the volume with a database, and names its folder", func() (map[string]string, error) {
				return d.refusal(ctx, d.onlyOther().has(hasDatabase))
			}})
	}
	return d.parts(d.deployOther(ctx),
		part{"The image warns about the volume with other files, names its folder, and starts", func() (map[string]string, error) {
			only := d.onlyOther()
			facts, err := d.messages(ctx, "start with a warning about "+otherFolder, func(facts map[string]string) error {
				if err := d.names(ctx, volumeCan, facts); err != nil {
					return err
				}
				status, err := d.planned(ctx)
				if err == nil && status != "active" {
					err = platform.Plain("the app with other files is not ready")
				}
				return err
			}, only.no(wrongFolder), only.no(volumeUnclear), only.has(hasFiles), only.has(volumeMissing), only.has(starts))
			if err == nil {
				facts["warned"] = volumeMissing
			}
			return facts, err
		}})
}

// wrongFolder has two apps with a volume at otherFolder. Only the second one also has a volume
// for the database. A deploy cannot move or add a volume, so each app gets its volumes at once.
func (d *Driver) wrongFolder(ctx context.Context) error {
	return d.parts(d.deployOther(ctx),
		part{"The image refuses this volume, and names its folder", func() (map[string]string, error) { return d.refusal(ctx) }},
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
			// The status alone cannot show a late start, so the log of the refused app decides again.
			only := d.onlyOther()
			return d.messages(ctx, "one ready app, and one that refuses", func(map[string]string) error {
				if err := d.live(ctx); err != nil {
					return err
				}
				return d.refused(ctx)
			}, only.no(creates), only.no(starts))
		}},
	)
}

// names wants the correct folder in each line about the place of the volume.
func (d *Driver) names(ctx context.Context, form *regexp.Regexp, facts map[string]string) error {
	list, err := d.search(ctx, d.Book.Bare, "volume")
	if err != nil {
		return err
	}
	found := false
	for _, line := range list {
		if m := form.FindStringSubmatch(line.Text); m != nil {
			if m[1] != otherFolder {
				return stop("the message names a different folder than " + otherFolder)
			}
			found = true
		}
	}
	if !found {
		return platform.Plain("the message does not name the folder " + otherFolder)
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
