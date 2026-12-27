package platform

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Target is one exact app of a run, with everything that belongs to it. It
// describes only a private app: nobody recorded the form of a public endpoint.
type Target struct {
	Profile string `json:"profile"`
	// App and Name are the ID and the name of the app. Both must fit.
	App    string `json:"app"`
	Name   string `json:"name"`
	Region string `json:"region"`
	// Containers are all containers of the app. One of them is Postgres.
	Containers []TargetContainer `json:"containers"`
	Volume     TargetVolume      `json:"volume"`
	// Foreign permits an image of a different project for Postgres.
	Foreign bool `json:"foreign,omitzero"`
	// Pod is unknown before the first observation.
	Pod string `json:"pod,omitempty"`
}

// TargetContainer is a container with its exact image.
type TargetContainer struct {
	Name string `json:"name"`
	// Image is NAME:TAG@sha256:DIGEST, and Registry is its ID in the account.
	Image    string `json:"image"`
	Registry string `json:"registry"`
}

// TargetVolume is the only volume of the app. ID is unknown before the first
// observation.
type TargetVolume struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
	GB   int    `json:"gb"`
}

// Live is the proof that exactly the target ran, with the ID of its volume and
// its pod. It has nothing else from the answers.
type Live struct {
	Target
	At time.Time `json:"at"`
}

// Absence is the proof that the target of a Live does not exist. It is one look: a
// resource can still appear late.
type Absence struct {
	Live Live      `json:"live"`
	At   time.Time `json:"at"`
}

// NotFoundCode is the exit code of GetApp for an app that does not exist.
const NotFoundCode = 1

// Check returns an error if the target is not complete.
func (t Target) Check() error {
	words := []string{t.Profile, t.App, t.Name, t.Region, t.Volume.Name}
	for _, optional := range []string{t.Volume.ID, t.Pod} {
		if optional != "" {
			words = append(words, optional)
		}
	}
	names := map[string]bool{}
	for _, c := range t.Containers {
		words = append(words, c.Name, c.Registry)
		if names[c.Name] || !pinned.MatchString(c.Image) || c.Name == Container && !t.Foreign && !imageName.MatchString(c.Image) {
			return Plain("target: each container needs its own name, and an image with a tag and a digest")
		}
		names[c.Name] = true
	}
	if slices.ContainsFunc(words, func(w string) bool { return !word.MatchString(w) }) {
		return Plain("target: a value is missing, or is not a name or an ID")
	}
	if !names[Container] || t.Volume.GB < MinVolume || t.Volume.GB > MaxVolume {
		return Plain(fmt.Sprintf("target: the container %s, and a volume with %d to %d GB, are necessary", Container, MinVolume, MaxVolume))
	}
	return nil
}

// Check returns an error if this is not the result of an observation.
func (l Live) Check(now time.Time) error {
	if err := l.Target.Check(); err != nil {
		return err
	}
	if l.Volume.ID == "" || l.Pod == "" || l.At.IsZero() || l.At.After(now) {
		return Plain("a complete earlier observation of the live app is necessary")
	}
	return nil
}

// The forms have only the fields that a check needs. The answers also have the
// environment of the containers and the address of the node: nothing keeps them.
type (
	appForm struct {
		ID         string          `json:"id"`
		Name       string          `json:"name"`
		Status     string          `json:"status"`
		Containers []containerForm `json:"containerTemplates"`
		Instances  []struct {
			Pod string `json:"podId"`
		} `json:"containerInstances"`
	}
	containerForm struct {
		Name     string `json:"name"`
		Image    string `json:"image"`
		Digest   string `json:"imageDigest"`
		Registry string `json:"imageRegistryId"`
	}
	volumeForm struct {
		ID        string   `json:"id"`
		Name      string   `json:"name"`
		Size      *float64 `json:"size"`
		Attached  *int     `json:"attachedInstancesCount"`
		Instances []struct {
			Region string `json:"region"`
			Status string `json:"status"`
		} `json:"volumeInstances"`
	}
)

// form reads exactly one JSON value. Its error never shows the answer.
func form(op Op, stdout []byte, into any) error {
	if json.Unmarshal(stdout, into) != nil {
		return Plain(string(op) + ": the output does not have the known form")
	}
	return nil
}

// parseList reads a list. Null is not an empty list.
func parseList[T any](op Op, stdout []byte) (list []T, err error) {
	if err = form(op, stdout, &list); err == nil && list == nil {
		err = Plain(string(op) + ": the output is not a list")
	}
	return list, err
}

// Answers are the outputs of the commands for a live app.
type Answers struct {
	Show, Get, Volumes, Endpoints []byte
}

// Compare compares the answers with the target, and completes the IDs of the volume
// and of the pod. An error names each difference, but never a value from the
// platform.
func (t Target) Compare(a Answers) (Target, error) { return t.compare(a, true) }

// CompareStarting is Compare for an app that starts, stops, or waits for an approval. So its
// state can be different, and it can be without a pod or an attached volume. All other
// differences are errors, also a volume in a different region.
func (t Target) CompareStarting(a Answers) error {
	t.Pod = ""
	_, err := t.compare(a, false)
	return err
}

func (t Target) compare(a Answers, runs bool) (Target, error) {
	if err := t.Check(); err != nil {
		return Target{}, err
	}
	var problems []string
	need := func(ok bool, text string) bool {
		if !ok {
			problems = append(problems, text)
		}
		return ok
	}

	var app, exact appForm
	if err := form(ShowApp, a.Show, &app); err != nil {
		return Target{}, err
	}
	if err := form(GetApp, a.Get, &exact); err != nil {
		return Target{}, err
	}
	volumes, err := parseList[volumeForm](ListVolumes, a.Volumes)
	if err != nil {
		return Target{}, err
	}
	endpoints, err := parseList[jsontext.Value](ListEndpoints, a.Endpoints)
	if err != nil {
		return Target{}, err
	}

	need(app.ID == t.App && app.Name == t.Name, "the app does not have this ID and this name")
	need(app.Status == "active" || !runs, "the app is not active")
	// Only this answer makes a later "not found" believable: it proves the path
	// and the account.
	need(exact.ID == t.App && exact.Name == t.Name, "the exact read of the app does not have this ID and this name")

	need(len(app.Containers) == len(t.Containers), "the app has a different number of containers")
	for _, want := range t.Containers {
		_, digest, _ := strings.Cut(want.Image, "@")
		need(slices.Contains(app.Containers, containerForm{want.Name, Shown(want.Image), digest, want.Registry}),
			"the container "+want.Name+" does not exist with this digest, this name of the image, and this registry")
	}

	// Two containers of one instance have the same pod.
	pods := map[string]bool{}
	for _, i := range app.Instances {
		pods[i.Pod] = true
	}
	if !runs {
		need(len(pods) <= 1, "the app has more than one pod")
	} else if need(len(pods) == 1 && word.MatchString(app.Instances[0].Pod), "the app does not have exactly one pod") {
		pod := app.Instances[0].Pod
		need(t.Pod == "" || t.Pod == pod, "the app has a different pod")
		t.Pod = pod
	}

	if need(len(volumes) == 1, "the app does not have exactly one volume") {
		v := volumes[0]
		need(word.MatchString(v.ID) && (t.Volume.ID == "" || t.Volume.ID == v.ID), "the volume has a different ID")
		need(v.Name == t.Volume.Name, "the volume has a different name")
		need(v.Size != nil && *v.Size == float64(t.Volume.GB), "the volume has a different size")
		known := v.Attached != nil && len(v.Instances) <= 1 && (len(v.Instances) == 0 || v.Instances[0].Region == t.Region)
		attached := known && *v.Attached == 1 && len(v.Instances) == 1 && v.Instances[0].Status == "attached"
		moves := !runs && known && (*v.Attached == 0 || *v.Attached == 1)
		need(attached || moves, "the volume is not attached exactly one time in the region of the target")
		t.Volume.ID = v.ID
	}
	need(len(endpoints) == 0, "the app has a public endpoint")
	if len(problems) > 0 {
		return Target{}, differs("this is not the wanted live app", problems)
	}
	return t, nil
}

// Remains are the outputs after a cleanup.
type Remains struct {
	Apps, Volumes []byte
	// Get is the output of GetApp, and Code is its exit code.
	Get  []byte
	Code int
}

// Absent proves that the target does not exist. Three answers are necessary: the
// exact app is not found, no app in the list has its ID or its name, and the list
// of its volumes is empty. The last list alone proves nothing, because the CLI
// also shows an empty list for an answer without volumes.
func (l Live) Absent(r Remains, now time.Time) error {
	if err := l.Check(now); err != nil {
		return err
	}
	apps, err := ParseList(ListApps, r.Apps)
	if err != nil {
		return err
	}
	volumes, err := parseList[volumeForm](ListVolumes, r.Volumes)
	if err != nil {
		return err
	}
	var problems []string
	if err := l.notFound(r.Get, r.Code); err != nil {
		problems = append(problems, err.Error())
	}
	if slices.ContainsFunc(apps, func(a Resource) bool { return a.ID == l.App || a.Name == l.Name }) {
		problems = append(problems, "the list still has an app with this ID or this name")
	}
	switch {
	case slices.ContainsFunc(volumes, func(v volumeForm) bool { return v.ID == l.Volume.ID }):
		problems = append(problems, "the volume of the run still exists")
	case len(volumes) > 0:
		problems = append(problems, "the app still has a different volume")
	}
	if len(problems) > 0 {
		return differs("the cleanup is not proven", problems)
	}
	return nil
}

// notFound accepts only the 404 of the API for this app. A proxy, a wrong path,
// a missing login, and each other failure have a different form.
func (l Live) notFound(stdout []byte, code int) error {
	if code == 0 {
		return Plain("the exact app still exists")
	}
	var reply struct {
		Error  jsontext.Value `json:"error"`
		Status int            `json:"status"`
	}
	var detail struct {
		Status *int    `json:"status"`
		ID     *string `json:"id"`
	}
	if code != NotFoundCode || json.Unmarshal(stdout, &reply, json.RejectUnknownMembers(true)) != nil ||
		reply.Status != 404 || reply.Error.Kind() != '{' || json.Unmarshal(reply.Error, &detail) != nil ||
		detail.Status != nil && *detail.Status != 404 || detail.ID != nil && *detail.ID != l.App {
		return Plain("the exact read of the app failed, and this is no proof that it is gone")
	}
	return nil
}

func differs(what string, problems []string) error {
	return Plain(what + ":\n- " + strings.Join(problems, "\n- "))
}
