package platform

import (
	"slices"
	"strings"
	"testing"
)

// The values are invented. The fields are from plans/bunny-cli-shapes.md.
const (
	apps  = `[{"id": "a1", "name": "one", "status": "active", "extra": {"x": 1}}, {"id": "a2", "name": "two", "status": "active"}]`
	zones = `[{"Id": 77, "Name": "one", "Region": "DE", "Password": "hunter2"}]`
)

func TestParseList(t *testing.T) {
	for _, c := range []struct {
		op   Op
		text string
		want []Resource
	}{
		{ListApps, apps + "\n", []Resource{{ID: "a1", Name: "one"}, {ID: "a2", Name: "two"}}},
		{ListZones, zones, []Resource{{ID: "77", Name: "one"}}},
		{ListApps, answer(t, "apps"), []Resource{{ID: "foreign-id", Name: "production"}}},
		{ListApps, "[]", nil},
	} {
		if got, err := ParseList(c.op, []byte(c.text)); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %+v, %v", c.op, got, err)
		}
	}
}

// TestParseListRefuses shows that a strange answer is an error, and never an
// empty list: an empty list proves a cleanup.
func TestParseListRefuses(t *testing.T) {
	notice := "Update available: 0.25.1 -> 0.26.0\n"
	for name, c := range map[string]struct {
		op   Op
		text string
	}{
		"nothing":          {ListApps, ""},
		"null":             {ListApps, "null"},
		"notice before":    {ListApps, notice + apps},
		"notice after":     {ListApps, apps + "\n" + notice},
		"only a notice":    {ListApps, notice},
		"two values":       {ListApps, "[] []"},
		"cut":              {ListApps, apps[:len(apps)-1]},
		"object":           {ListApps, `{"items": [], "hasMore": true}`},
		"null in the list": {ListApps, "[null]"},
		"no ID":            {ListApps, `[{"name": "hunter2", "status": "x"}]`},
		"empty ID":         {ListApps, `[{"id": "", "name": "hunter2", "status": "x"}]`},
		"ID is null":       {ListApps, `[{"id": null, "name": "hunter2", "status": "x"}]`},
		"part of a number": {ListZones, `[{"Id": 7.5, "Name": "hunter2", "Region": "DE"}]`},
		"no name":          {ListApps, `[{"id": "a1", "status": "x"}]`},
		"name is a number": {ListApps, `[{"id": "a1", "name": 5, "status": "x"}]`},
		"status is null":   {ListApps, `[{"id": "a1", "name": "hunter2", "status": null}]`},
		"region is empty":  {ListZones, `[{"Id": 7, "Name": "hunter2", "Region": ""}]`},
		"no status":        {ListApps, `[{"id": "a1", "name": "hunter2"}]`},
		"ID twice":         {ListApps, `[{"id": "a1", "id": "hunter2", "name": "x", "status": "x"}]`},
		"zones as apps":    {ListApps, zones},
		"apps as zones":    {ListZones, apps},
		"volumes":          {ListVolumes, apps}, // Nobody saw this answer yet.
		"creation":         {DeployApp, apps},
		"missing app":      {ListApps, answer(t, "missing")},
	} {
		got, err := ParseList(c.op, []byte(c.text))
		if err == nil || got != nil {
			t.Errorf("%s: %+v, %v", name, got, err)
		} else if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "Update") {
			t.Errorf("%s: the error shows the answer: %v", name, err)
		}
	}
}
