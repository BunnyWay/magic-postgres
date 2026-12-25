package memory

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/ownership"
)

func TestConditions(t *testing.T) {
	ctx, b := t.Context(), &Backend{}
	if b.Guarantees() != (ownership.Guarantees{AtomicCreate: true, AtomicReplace: true, FreshRead: true}) {
		t.Errorf("guarantees: %+v", b.Guarantees())
	}
	if r := b.Read(ctx); r.State != ownership.Absent {
		t.Errorf("no record: %+v", r)
	}
	for _, v := range []ownership.Version{"", "1"} {
		if w := b.Replace(ctx, v, []byte("x")); w.State != ownership.Refused || b.Read(ctx).State != ownership.Absent {
			t.Errorf("a replace of version %q without a record: %+v", v, w)
		}
	}
	first := b.Create(ctx, []byte("same"))
	if first.State != ownership.Written || first.Version == "" {
		t.Fatalf("create: %+v", first)
	}
	if w := b.Create(ctx, []byte("other")); w.State != ownership.Refused || w.Version != "" {
		t.Errorf("second create: %+v", w)
	}
	second := b.Replace(ctx, first.Version, []byte("same"))
	if second.State != ownership.Written || second.Version == first.Version {
		t.Errorf("a replace with the same content needs a new version: %+v, %+v", first, second)
	}
	if w := b.Replace(ctx, first.Version, []byte("late")); w.State != ownership.Refused {
		t.Errorf("replace of an old version: %+v", w)
	}
	if r := b.Read(ctx); r.State != ownership.Found || string(r.Body) != "same" || r.Version != second.Version {
		t.Errorf("read: %+v", r)
	}
}

func TestBodyIsACopy(t *testing.T) {
	ctx, b := t.Context(), &Backend{}
	body := []byte("good")
	b.Create(ctx, body)
	body[0] = 'X'
	b.Read(ctx).Body[1] = 'X'
	if got := string(b.Read(ctx).Body); got != "good" {
		t.Errorf("the caller changed the record: %q", got)
	}
}

func TestCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	b := &Backend{}
	if w := b.Create(ctx, []byte("x")); w.State != ownership.WriteUnknown {
		t.Errorf("create: %+v", w)
	}
	if r := b.Read(ctx); r.State != ownership.ReadUnknown {
		t.Errorf("read: %+v", r)
	}
	if r := b.Read(t.Context()); r.State != ownership.Absent {
		t.Errorf("a cancelled create wrote: %+v", r)
	}
}

func TestRace(t *testing.T) {
	const writers = 32
	ctx := t.Context()
	for round := range 200 {
		b := &Backend{}
		if winners(writers, func(i int) ownership.Writing { return b.Create(ctx, fmt.Append(nil, i)) }) != 1 {
			t.Fatalf("round %d: not exactly one create", round)
		}
		v := b.Read(ctx).Version
		if winners(writers, func(i int) ownership.Writing { return b.Replace(ctx, v, fmt.Append(nil, i)) }) != 1 {
			t.Fatalf("round %d: not exactly one replace", round)
		}
	}
}

func winners(n int, write func(int) ownership.Writing) (count int) {
	answers, start := make([]ownership.Writing, n), make(chan struct{})
	var all sync.WaitGroup
	for i := range n {
		all.Go(func() {
			<-start
			answers[i] = write(i)
		})
	}
	close(start)
	all.Wait()
	for _, a := range answers {
		if a.State == ownership.Written {
			count++
		}
	}
	return count
}
