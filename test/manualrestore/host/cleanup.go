package host

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// Cleanup continues the cleanup of a run that did not end, for example after
// SIGKILL. It needs only the folder of the run.
func (d *Driver) Cleanup(ctx context.Context) error {
	unlock, err := lock(d.Dir)
	if err != nil {
		return err
	}
	defer unlock()
	if d.book, err = loadLedger(d.Dir); err != nil {
		return err
	}
	if d.book.Simulated != d.Simulated {
		return platform.Plain("a rehearsal and a real run must stay apart")
	}
	d.Config = d.book.Config
	// From now on, the run cannot continue.
	closed := closeProgress(d.Dir)
	d.connect(true)
	os.RemoveAll(filepath.Join(d.Dir, privateDir)) // Also with a wrong CLI. cleanup reports an error.
	if err := d.version(ctx); err != nil {
		return err
	}
	return errors.Join(d.cleanup(ctx), closed)
}

// cleanup removes everything that this run created, or perhaps created. The end of
// ctx does not stop it. A problem with one resource does not stop the others.
func (d *Driver) cleanup(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.Time.Cleanup)
	defer cancel()
	d.say("Clean up")
	d.gate.closed = true
	var problems []error
	if os.RemoveAll(filepath.Join(d.Dir, privateDir)) != nil {
		problems = append(problems, platform.Plain("delete the folder private yourself: it has secrets"))
	}
	for _, r := range d.book.all() {
		if r.State == Planned || r.State == Gone {
			continue
		}
		if err := d.remove(ctx, r); err != nil {
			problems = append(problems, fmt.Errorf("NOT REMOVED: %s %s, ID %q: %w", r.Kind, r.Name, r.ID, err))
		}
	}
	return errors.Join(problems...)
}

// tries is how often the cleanup repeats a stop or a deletion that failed.
const tries = 3

func (d *Driver) remove(ctx context.Context, r *Resource) error {
	// A creation without an answer can have an effect later, so wait for it.
	there := false
	if err := d.absent(ctx, r, func() { there = true }); err != nil {
		return err
	}
	if !there {
		return d.gone(r)
	}
	remove := []platform.Op{platform.UndeployApp, platform.DeleteApp}
	if r.Kind == platform.Zone {
		remove = []platform.Op{platform.DeleteZone}
	}
	var failed error
	for _, op := range remove {
		// Directly before each change, the ID and the name must still fit. An error
		// is not the end: the change can still have an effect. A failed stop does
		// not prevent the deletion.
		for range tries {
			present := false
			err := d.until(ctx, d.Time.Gone, "answer about "+r.Name, func() (_ bool, err error) {
				present, err = d.mine(ctx, r)
				return true, err
			})
			if err != nil {
				return err
			}
			if !present {
				failed = nil
				break
			}
			if failed = d.change(ctx, emptyDir, d.command(op, *r)); failed == nil {
				break
			}
		}
	}
	if err := d.absent(ctx, r, nil); err != nil {
		return errors.Join(failed, err)
	}
	return d.gone(r)
}

func (d *Driver) gone(r *Resource) error {
	r.State = Gone
	return d.book.save(d.Dir)
}

// mine tells if the resource exists. All its identities must fit.
func (d *Driver) mine(ctx context.Context, r *Resource) (bool, error) {
	there, err := d.find(ctx, r)
	if err != nil || !there || r.Kind == platform.Zone {
		return there, err
	}
	missing, err := d.missing(ctx, r)
	if err != nil {
		return false, err
	}
	if missing {
		return false, platform.Plain("the list has the app, but the exact read does not")
	}
	volumes, err := d.volumes(ctx, r)
	if err == nil && len(volumes) == 1 && r.Volume == "" {
		r.Volume = volumes[0].ID
		err = d.book.save(d.Dir)
	}
	return true, err
}

// absent returns without an error after several looks that find nothing. A failed
// look never counts. With seen, it also ends when it finds the resource.
func (d *Driver) absent(ctx context.Context, r *Resource, seen func()) error {
	limit := d.Time.Gone
	late := r.Began.Add(d.Time.Late)
	if r.ID == "" {
		limit += time.Until(late)
	}
	r.Absent = nil
	return d.until(ctx, max(limit, d.Time.Gone), "proof that it does not exist", func() (bool, error) {
		there, err := d.find(ctx, r)
		if err == nil && there && seen != nil {
			seen()
			return true, nil
		}
		if err == nil && !there && r.Kind == platform.App && r.ID != "" {
			err = d.leftOf(ctx, r)
		}
		if err != nil || there {
			r.Absent = nil
			return false, err
		}
		r.Absent = append(r.Absent, time.Now().UTC())
		return len(r.Absent) >= d.Time.Looks && (r.ID != "" || time.Now().After(late)), nil
	})
}

// leftOf returns an error if the exact app or its volume still exists. Directly after
// a deletion, the list can still have the volume, so absent looks again.
func (d *Driver) leftOf(ctx context.Context, r *Resource) error {
	missing, err := d.missing(ctx, r)
	if err != nil {
		return err
	}
	volumes, err := d.volumes(ctx, r)
	if err != nil {
		return err
	}
	if !missing || len(volumes) > 0 {
		return platform.Plain("the exact app or its volume still exists")
	}
	return nil
}

// same refuses the exact read of an app with a different ID or name.
func same(text []byte, r *Resource) error {
	var app struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if json.Unmarshal(text, &app) != nil {
		return platform.Plain("the exact read of the app does not have the known form")
	}
	if app.ID != r.ID || app.Name != r.Name {
		return stop(r.Name + ": the exact read shows a different app, so nothing is changed")
	}
	return nil
}

// missing reads the exact app. Only the 404 of the API for this ID means that it is
// missing. A live check with the CLI 0.22.0 recorded this form.
func (d *Driver) missing(ctx context.Context, r *Resource) (bool, error) {
	reply, err := d.read(ctx, platform.GetApp, *r)
	if err != nil {
		return false, err
	}
	if reply.Code == 0 {
		return false, same(reply.Out, r)
	}
	var no struct {
		Status int `json:"status"`
		Error  struct {
			Title    string `json:"title"`
			Status   int    `json:"status"`
			Detail   string `json:"detail"`
			Instance string `json:"instance"`
		} `json:"error"`
	}
	if reply.Code != platform.NotFoundCode || json.Unmarshal(reply.Out, &no) != nil || no.Status != 404 || no.Error.Status != 404 ||
		no.Error.Title != "Not Found" || (no.Error.Detail != "Application not found" && no.Error.Detail != "Application not found.") || no.Error.Instance != "/v3/apps/"+r.ID {
		return false, platform.Plain("the exact read of the app failed, and this is no proof that it is gone")
	}
	return true, nil
}
