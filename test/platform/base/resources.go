package base

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// ErrTwice and ErrOther are the two refusals of Find that a tool can tell in its own words.
var (
	ErrTwice = errors.New("more than one app or zone has this name. A person must look at them")
	ErrOther = errors.New("the name and the ID do not belong together, so nothing is changed")
)

// Find looks in the complete account for exactly this resource, and learns its ID.
// The name is random, and no resource had it before the run.
func (s *Session[C]) Find(ctx context.Context, r *Resource) (bool, error) {
	fit := Fatal{fmt.Errorf("%s: %w", r.Name, ErrOther)}
	op := platform.ListApps
	if r.Kind == platform.Zone {
		op = platform.ListZones
	}
	reply, err := s.Read(ctx, op, &Resource{})
	if err != nil {
		return false, err
	}
	list, err := platform.ParseList(op, reply.Out)
	if err != nil {
		return false, err
	}
	s.look = Look{time.Now().UTC(), len(list)}
	var found []string
	for _, x := range list {
		if r.ID != "" && (x.ID == r.ID && x.Name != r.Name || x.Name == r.ID) {
			return false, fit
		}
		if x.Name != r.Name {
			continue
		}
		if !r.usable(x.ID) {
			return false, Stop(r.Name + ": the ID does not have the known form. A person must look at it")
		}
		found = append(found, x.ID)
	}
	if r.ID == "" {
		if len(found) == 0 || r.State != Creating {
			return len(found) > 0, nil // Before the creation, true means that the name is not free.
		}
		if len(found) > 1 {
			// Nobody knows which one is from this run.
			return false, Fatal{fmt.Errorf("%s: %w", r.Name, ErrTwice)}
		}
		r.ID, r.State = found[0], Owned
		return true, s.Save()
	}
	there := false
	for _, id := range found {
		switch {
		case id == r.ID:
			there = true
		case slices.ContainsFunc(s.all(), func(o *Resource) bool { return o.ID == id }):
		case !s.Book.StartAsked.IsZero() && r.Name == s.Book.App.Name:
			s.Book.Extra = append(s.Book.Extra, &Resource{Kind: platform.App, Name: r.Name, State: Owned, ID: id, Began: s.Book.StartAsked})
			if err := s.Save(); err != nil {
				return false, err
			}
			if !s.Closing {
				return false, Stop(r.Name + ": the start created a second app, so more than one app has this name. The cleanup removes both")
			}
		default:
			return false, fit
		}
	}
	return there, nil
}

// Begin proves that the name is free, and saves the intent. After it, the resource can exist.
func (s *Session[C]) Begin(ctx context.Context, r *Resource) error {
	if there, err := s.Find(ctx, r); err != nil {
		return err
	} else if there {
		return Stop("a resource already has the name " + r.Name)
	}
	if err := ctx.Err(); err != nil {
		return err // Without an intent, the cleanup does not wait for the resource.
	}
	r.State, r.Began = Creating, time.Now().UTC()
	return s.Save()
}

// Create begins, and creates the resource. After an error, it can still exist, so the test
// stops, and the cleanup looks for it.
func (s *Session[C]) Create(ctx context.Context, r *Resource, dir string, args []string) error {
	if err := s.Begin(ctx, r); err != nil {
		return err
	}
	if err := s.change(ctx, dir, args); err != nil {
		return err
	}
	return s.Until(ctx, s.Time.Ready, "sign of "+r.Name, func() (bool, error) { return s.Find(ctx, r) })
}

// Live proves the exact private app: ID, name, digests, registry, one pod, one attached
// volume, and no endpoint. A volume with a different ID ends the test. want returns the planned
// app. If the plan has Parts.Other, rest proves this volume, and returns the list without it.
func (s *Session[C]) Live(ctx context.Context, r *Resource, want func(Resource) platform.Target, rest func([]Volume, []byte) ([]byte, error)) error {
	if there, err := s.Find(ctx, r); err != nil || !there {
		return errors.Join(err, platform.Plain("the app is not in the list"))
	}
	endpoints, err := s.NoEndpoint(ctx, r)
	if err != nil {
		return err
	}
	return s.Exact(ctx, r, endpoints, want, rest)
}

// Exact is Live without the list of the apps and without the endpoints, for a tool with its own check
// of them. endpoints is the answer that the plan is compared with.
func (s *Session[C]) Exact(ctx context.Context, r *Resource, endpoints []byte, want func(Resource) platform.Target, rest func([]Volume, []byte) ([]byte, error)) error {
	a := platform.Answers{Endpoints: endpoints}
	for _, x := range []struct {
		op   platform.Op
		into *[]byte
	}{{platform.ShowApp, &a.Show}, {platform.GetApp, &a.Get}} {
		reply, err := s.Read(ctx, x.op, r)
		if err != nil {
			return err
		}
		if reply.Code != 0 { // Read permits a code for GetApp, because the cleanup needs the 404.
			return platform.Plain(fmt.Sprintf("%s: the CLI ended with the code %d", x.op, reply.Code))
		}
		*x.into = reply.Out
	}
	list, text, err := s.Volumes(ctx, r)
	if err != nil {
		return err
	}
	if len(list) == 0 && r.Volume != "" {
		return platform.Plain("the volume is not in the list")
	}
	if a.Volumes = text; s.Book.Config.Parts().Other != "" {
		if a.Volumes, err = rest(list, text); err != nil {
			return err
		}
	}
	planned := *r
	planned.Pod = "" // A restart can give a new pod.
	found, err := want(planned).Compare(a)
	if err != nil {
		return err
	}
	r.Volume, r.Pod = found.Volume.ID, found.Pod
	return s.Save()
}

// NoEndpoint proves that the app has no endpoint, and returns the answer.
func (s *Session[C]) NoEndpoint(ctx context.Context, r *Resource) ([]byte, error) {
	reply, err := s.Read(ctx, platform.ListEndpoints, r)
	if err != nil {
		return nil, err
	}
	var endpoints []jsontext.Value
	if json.Unmarshal(reply.Out, &endpoints) != nil || endpoints == nil || len(endpoints) > 0 {
		return nil, Stop("there is no proof that the app has no endpoint")
	}
	return reply.Out, nil
}

// Volume is one entry in the list of the volumes of an app.
type Volume struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Attached *int    `json:"attachedInstancesCount"`
	Size     float64 `json:"size"`
	// Mounts has one entry for each container with the volume.
	Mounts []struct {
		Container string `json:"containerName"`
		Folder    string `json:"mountPath"`
	} `json:"mounts"`
	// Instances have the region. A free volume can have none.
	Instances []Instance `json:"volumeInstances"`
}

// Volumes returns the volumes of the app, and the answer. It refuses a volume that is not planned.
func (s *Session[C]) Volumes(ctx context.Context, r *Resource) (list []Volume, text []byte, err error) {
	reply, err := s.Read(ctx, platform.ListVolumes, r)
	if err != nil {
		return nil, nil, err
	}
	if json.Unmarshal(reply.Out, &list) != nil || list == nil {
		return nil, nil, platform.Plain("the list of the volumes does not have the known form")
	}
	planned := s.Book.volumes(r)
	for _, v := range list {
		id, ok := planned[v.Name]
		delete(planned, v.Name) // A second volume with this name is not planned.
		if !ok || !platform.IsWord(v.ID) || id != "" && v.ID != id {
			return nil, nil, Stop(r.Name + ": the app has a second or a different volume: a volume that is not planned, so nothing is changed")
		}
	}
	return list, reply.Out, nil
}

// StopApp stops the app, and proves several times that no instance runs, and that
// its volume is still there but not attached. This is no proof for a takeover.
func (s *Session[C]) StopApp(ctx context.Context) error {
	args, err := s.Command(platform.UndeployApp, s.Book.App)
	if err != nil {
		return err
	}
	// A stop can repeat. After a lost answer, only the looks decide.
	var sent error
	for range 3 {
		if sent = s.change(ctx, EmptyDir, args); sent == nil {
			break
		} else if _, ok := errors.AsType[Fatal](sent); ok {
			return sent
		}
	}
	if err := s.Stopped(ctx); err != nil {
		return errors.Join(sent, err)
	}
	return nil
}

// Stopped is the proof of StopApp, for a tool that sends the stop itself.
func (s *Session[C]) Stopped(ctx context.Context) error {
	return s.Several(ctx, s.Time.Ready, "complete stop", func() error { return s.stopped(ctx, s.Book.App) })
}

func (s *Session[C]) stopped(ctx context.Context, r *Resource) error {
	reply, err := s.Read(ctx, platform.ShowApp, r)
	if err != nil {
		return err
	}
	var app struct {
		ID        string            `json:"id"`
		Name      string            `json:"name"`
		Status    string            `json:"status"`
		Instances *[]jsontext.Value `json:"containerInstances"`
	}
	if json.Unmarshal(reply.Out, &app) != nil {
		return platform.Plain("apps show does not have the known form")
	}
	if app.ID != r.ID || app.Name != r.Name {
		return Stop("the platform shows a different app")
	}
	list, _, err := s.Volumes(ctx, r)
	if err != nil {
		return err
	}
	if app.Status != "inactive" || app.Instances == nil || len(*app.Instances) > 0 {
		return platform.Plain("an instance can still run")
	}
	if len(list) != 1 || list[0].Attached == nil || *list[0].Attached != 0 {
		return platform.Plain("the volume is missing, or still attached")
	}
	return nil
}

// StartApp starts the stopped app again with Redeploy. live proves the exact app.
func (s *Session[C]) StartApp(ctx context.Context, args []string, change func() error, live func() error) error {
	app := s.Book.App
	if err := s.Until(ctx, s.Time.Ready, "answer about the stopped app", func() (bool, error) {
		there, err := s.Find(ctx, app)
		if err == nil && !there {
			err = Stop("the stopped app does not exist")
		}
		return true, err
	}); err != nil {
		return err
	}
	// After a lost answer, the exact app decides.
	sent, err := s.Redeploy(ctx, args, change)
	if err != nil {
		return err
	}
	if err := s.Until(ctx, s.Time.Ready, "ready app after the start", func() (bool, error) { return true, live() }); err != nil {
		return errors.Join(sent, err)
	}
	if s.Book.Started {
		return nil
	}
	s.Book.Started = true
	return s.Save()
}

// Redeploy deploys a stopped app one more time with args, in the folder of the first deployment. The
// CLI must know the app there: without its ID in the folder, a deployment could create a new app,
// or change a different one.
// change changes the settings before the start, or does nothing. sent is the answer of the CLI: after
// an error there, the app can still start, and nobody sends the start a second time.
func (s *Session[C]) Redeploy(ctx context.Context, args []string, change func() error) (sent, err error) {
	// The CLI deploys to the app in the field id. The ID at a different place proves nothing.
	var link struct {
		ID string `json:"id"`
	}
	text, err := os.ReadFile(filepath.Join(s.Dir, LinkFile))
	if err != nil || json.Unmarshal(text, &link) != nil || link.ID != s.Book.App.ID {
		return nil, Stop("BLOCKED: the CLI did not save the ID of the app in its folder, so a start could create a second app")
	}
	s.Book.StartAsked, s.Book.Started = time.Now().UTC(), false // It can be the second start.
	if err := s.Save(); err != nil {
		return nil, err
	}
	if err := change(); err != nil {
		return nil, err
	}
	sent = s.change(ctx, AppDir, args)
	if _, ok := errors.AsType[Fatal](sent); ok {
		return nil, sent
	}
	if s.Book.Started = sent == nil; s.Book.Started {
		err = s.Save()
	}
	return sent, err
}

// NewZone creates the zone of the run, proves that no public address leads to it, and returns
// its credentials.
func (s *Session[C]) NewZone(ctx context.Context) (endpoint, key string, err error) {
	if err := s.CreateZone(ctx); err != nil {
		return "", "", err
	}
	return s.Credentials(ctx, KeyDir)
}

// CreateZone is NewZone without the credentials.
func (s *Session[C]) CreateZone(ctx context.Context) error {
	args, err := s.Command(platform.CreateZone, s.Book.Zone)
	if err != nil {
		return err
	}
	if err := s.Create(ctx, s.Book.Zone, EmptyDir, args); err != nil {
		return err
	}
	return s.Isolated(ctx, s.Book.Zone)
}

// Isolated proves that the zone is in its recorded region, and that it has no pull zone.
func (s *Session[C]) Isolated(ctx context.Context, r *Resource) error {
	reply, err := s.Read(ctx, platform.ListZones, &Resource{})
	if err != nil {
		return err
	}
	var zones []struct {
		ID        jsontext.Value    `json:"Id"`
		Region    string            `json:"Region"`
		PullZones *[]jsontext.Value `json:"PullZones"`
	}
	if json.Unmarshal(reply.Out, &zones) != nil {
		return platform.Plain("the list of the zones does not have the known form")
	}
	for _, z := range zones {
		if strings.Trim(string(z.ID), `"`) == r.ID {
			if z.Region != r.Region.Code() || z.PullZones == nil || len(*z.PullZones) > 0 {
				return platform.Plain("the zone has a different region, or there is no proof that it has no pull zone")
			}
			return nil
		}
	}
	return platform.Plain("the zone is not in the list")
}

// Shape has all names in the .env file that "storage zones credentials" saves.
type Shape struct {
	Endpoint, Bucket, Secret, Region string
}

// Recorded has the names of a storage preflight with the CLI 0.22.0. It did not
// record the values, so the tools compare them.
var Recorded = Shape{Endpoint: "AWS_ENDPOINT_URL", Bucket: "AWS_ACCESS_KEY_ID", Secret: "AWS_SECRET_ACCESS_KEY", Region: "AWS_REGION"}

var password = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]{8,200}\z`)

// IsPassword tells if .env can have this value without quotes, for each reader.
func IsPassword(s string) bool { return password.MatchString(s) }

// Credentials lets the CLI save a password of the zone in the new private folder dir, reads the
// file as text, and deletes it. more has other options of the command, as --read-only.
func (s *Session[C]) Credentials(ctx context.Context, dir string, more ...string) (endpoint, key string, err error) {
	path := filepath.Join(s.Dir, dir)
	if err := os.Mkdir(path, 0o700); err != nil {
		return "", "", err
	}
	defer os.RemoveAll(path)
	file := filepath.Join(path, ".env")
	if err := os.WriteFile(file, nil, 0o600); err != nil { // The CLI keeps the mode.
		return "", "", err
	}
	args := append([]string{"storage", "zones", "credentials", s.Book.Zone.ID, "--connection", "s3"}, more...)
	if err := s.change(ctx, dir, append(args, "--save-env", "--profile", s.Book.Config.Account(), "--output", "json")); err != nil {
		return "", "", err
	}
	unknown := platform.Plain("the answer about the password does not have the known form for this zone")
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() > 64<<10 {
		return "", "", unknown
	}
	text, err := os.ReadFile(file)
	if err != nil {
		return "", "", unknown
	}
	values, once := ParseEnv(string(text))
	if key = values[s.Shape.Secret]; !IsPassword(key) {
		return "", "", unknown // A short text could also be a part of each command, so do not hide it.
	}
	s.Hide(key)
	endpoint, https := strings.CutPrefix(values[s.Shape.Endpoint], "https://")
	place := s.Book.Zone.Region
	local := s.Class != ClassPlatform && place.S3Port(endpoint)
	// The tool knows each value. A fifth line is the address of a pull zone, for example.
	if !once || !https || endpoint != place.S3Host() && !local || len(values) != 4 || values[s.Shape.Bucket] != s.Book.Zone.Name || values[s.Shape.Region] != place.S3Region() {
		return "", "", unknown
	}
	return endpoint, key, nil
}

// ParseEnv reads NAME=VALUE, with simple quotes or without. It is false if a name is there two
// times, because a different reader could take the other value.
func ParseEnv(text string) (values map[string]string, once bool) {
	values, once = map[string]string{}, true
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line == "" || line[0] == '#' {
			continue
		}
		name, value, _ := strings.Cut(line, "=")
		if len(value) > 1 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		if _, twice := values[name]; twice {
			once = false
		}
		values[name] = value
	}
	return values, once
}
