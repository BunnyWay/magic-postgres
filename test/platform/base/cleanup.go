package base

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// Cleanup continues the cleanup of a run that did not end, for example after SIGKILL. It
// needs only the folder of the run, and it creates nothing. You can repeat it.
func (s *Session[C]) Cleanup(ctx context.Context) error {
	return s.CleanupWith(ctx, func() (err error) {
		if s.Book, err = Load[C](s.Dir); err == nil && s.Book.Class != s.Class {
			err = platform.Plain("a simulation and a real run must stay apart")
		}
		return err
	})
}

// CleanupWith is Cleanup for a tool with its own form of the record. load reads and checks it.
func (s *Session[C]) CleanupWith(ctx context.Context, load func() error) error {
	if !filepath.IsAbs(s.Dir) {
		return platform.Plain("the folder of the run needs an absolute path")
	}
	unlock, err := Lock(s.Dir, "a different process uses this run")
	if err != nil {
		return err
	}
	defer unlock()
	if err := load(); err != nil {
		return err
	}
	os.RemoveAll(filepath.Join(s.Dir, PrivateDir)) // Also with a wrong CLI. clean reports an error.
	if err := s.Version(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	return s.clean(ctx)
}

// clean removes everything that this run created, or perhaps created. The end of
// ctx does not stop it.
func (s *Session[C]) clean(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.Time.Cleanup)
	defer cancel()
	s.Log("# Clean up")
	s.Closing = true
	var problems []error
	if os.RemoveAll(filepath.Join(s.Dir, PrivateDir)) != nil {
		problems = append(problems, platform.Plain("delete the folder private yourself: it has secrets"))
	}
	// A start without an answer can create a second app later.
	if !s.Book.StartAsked.IsZero() && !s.Book.Started && s.Book.App.State == Owned {
		if err := s.appears(ctx, s.Book.StartAsked, "end of the wait for a second app", func() (bool, error) {
			_, err := s.Find(ctx, s.Book.App)
			return len(s.Book.Extra) > 0, err
		}); err != nil {
			problems = append(problems, err)
		}
	}
	// Extra can become longer during the loop.
	for done := map[*Resource]bool{}; ; {
		i := slices.IndexFunc(s.all(), func(r *Resource) bool { return !done[r] })
		if i < 0 {
			break
		}
		r := s.all()[i]
		done[r] = true
		if r.State == Planned || r.State == Gone {
			continue
		}
		if err := s.remove(ctx, r); err != nil {
			problems = append(problems, fmt.Errorf("NOT REMOVED: %s %s, ID %q: %w", r.Kind, r.Name, r.ID, err))
		}
	}
	s.Book.Closed = len(problems) == 0
	return errors.Join(append(problems, s.Save())...)
}

// appears waits for a resource that a command without an answer can still create.
func (s *Session[C]) appears(ctx context.Context, began time.Time, what string, there func() (bool, error)) error {
	late := began.Add(s.Time.Late)
	return s.Until(ctx, max(time.Until(late), 0)+s.Time.Gone, what, func() (bool, error) {
		found, err := there()
		return found || time.Now().After(late), err
	})
}

func (s *Session[C]) remove(ctx context.Context, r *Resource) error {
	if r.ID == "" {
		if err := s.appears(ctx, r.Began, "answer about "+r.Name, func() (bool, error) { return s.Find(ctx, r) }); err != nil {
			return err
		}
		if r.ID == "" {
			return s.gone(ctx, r)
		}
	}
	ops := []platform.Op{platform.UndeployApp, platform.DeleteApp}
	if r.Kind == platform.Zone {
		ops = []platform.Op{platform.DeleteZone}
	} else if s.Own != nil {
		ops = []platform.Op{platform.DeleteApp}
	}
	var failed error
	for _, op := range ops {
		for range 3 { // A failed change can still have an effect, so look first.
			there := false
			if err := s.Until(ctx, s.Time.Gone, "answer about "+r.Name, func() (_ bool, err error) {
				if there, err = s.Find(ctx, r); err == nil && there && r.Kind == platform.App {
					_, _, err = s.Volumes(ctx, r)
				}
				return true, err
			}); err != nil {
				return err
			}
			if !there {
				failed = nil
				break
			}
			if s.Own != nil && r.Kind == platform.App {
				s.Own.Before(ctx, r)
			}
			args, err := s.Command(op, r)
			if err != nil {
				return err
			}
			if failed = s.change(ctx, EmptyDir, args); failed == nil {
				break
			}
		}
	}
	if err := s.gone(ctx, r); err != nil {
		return errors.Join(err, failed)
	}
	return nil // The proof counts, and not the answer of the deletion.
}

// gone needs several looks that find nothing.
func (s *Session[C]) gone(ctx context.Context, r *Resource) error {
	var looks []Look
	if err := s.Several(ctx, s.Time.Gone, "proof that it is gone", func() error {
		there, err := s.Find(ctx, r)
		look := s.look
		if err == nil && there {
			err = platform.Plain(r.Name + " still exists")
		}
		if err == nil && r.Kind == platform.App && r.ID != "" {
			err = s.nothingLeft(ctx, r)
		}
		if looks = append(looks, look); err != nil {
			looks = nil
		}
		return err
	}); err != nil {
		return err
	}
	r.State, r.Absent = Gone, looks
	return s.Save()
}

// Missing tells if the exact read of an app has the recorded 404 for this ID. detail is the text of
// the platform.
func Missing(reply Reply, id string) (detail string, ok bool) {
	var no struct {
		Status int `json:"status"`
		Error  struct {
			Title    string `json:"title"`
			Status   int    `json:"status"`
			Detail   string `json:"detail"`
			Instance string `json:"instance"`
		} `json:"error"`
	}
	ok = reply.Code == platform.NotFoundCode && json.Unmarshal(reply.Out, &no) == nil && no.Status == 404 && no.Error.Status == 404 &&
		no.Error.Title == "Not Found" && no.Error.Instance == "/v3/apps/"+id
	return no.Error.Detail, ok
}

// nothingLeft wants the recorded 404 for this exact app, and an empty list of its
// volumes. The empty list alone proves nothing.
func (s *Session[C]) nothingLeft(ctx context.Context, r *Resource) error {
	reply, err := s.Read(ctx, platform.GetApp, r)
	if err != nil {
		return err
	}
	if _, ok := Missing(reply, r.ID); !ok {
		return platform.Plain("the platform does not say that the app is gone")
	}
	list, _, err := s.Volumes(ctx, r)
	if err == nil && len(list) > 0 {
		err = platform.Plain("the volume still exists")
	}
	if err == nil && s.Own != nil {
		err = s.Own.Closed(ctx, r)
	}
	return err
}
