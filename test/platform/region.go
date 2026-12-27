package platform

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Regions is the one setting for the regions of new runs. To add, remove, or replace a region, change
// only this list. No tool and no test of the live list has its own one. An older run keeps the
// region of its record.
var Regions = []Region{
	{Apps: "PL", Zone: "DE"},
	{Apps: "ES", Zone: "DE"},
	{Apps: "IT", Zone: "DE"},
}

// Region is one region that a new run can select.
type Region struct {
	// Apps has the apps and the volumes.
	Apps Place
	// Zone has the storage zone that belongs to them. The platform must have the tier of the tools there.
	Zone Place
}

// firstPlace is the region of a record without one. All apps and zones were there before the tools
// could select a region. A new run never gets it from here.
const firstPlace = "DE"

// Place is a region of the platform. It is in the record of the run, and never changes there.
type Place string

var placeCode = regexp.MustCompile(`^[A-Z]{2,3}\z`)

// RegionNames has the regions that a new run can select, in the order of the setting.
func RegionNames() (list []Place) {
	for _, e := range Regions {
		list = append(list, e.Apps)
	}
	return list
}

// New permits a new run only in a region of the setting, and gives the region of its zone. There
// is no default.
func (p Place) New() (zone Place, err error) {
	i := slices.IndexFunc(Regions, func(e Region) bool { return e.Apps == p })
	if p == "" || i < 0 {
		return "", Plain(fmt.Sprintf("the region of a new run must be one of %v, and not %q", RegionNames(), string(p)))
	}
	if zone = Regions[i].Zone; !placeCode.MatchString(string(p)) || !placeCode.MatchString(string(zone)) {
		return "", Plain(fmt.Sprintf("the setting does not name the region %q and the one of its zone", string(p)))
	}
	return zone, nil
}

// RegionHelp describes the option of a tool for its region.
func RegionHelp() string {
	return fmt.Sprintf("region of all apps and volumes, one of %v, with no default", RegionNames())
}

// Check refuses a record without the form of a region. The region can be missing in the setting.
func (p Place) Check() error {
	if p != "" && !placeCode.MatchString(string(p)) {
		return Plain("the region does not have the known form")
	}
	return nil
}

// Code is the region of a record, also of one without a region.
func (p Place) Code() string { return string(cmp.Or(p, firstPlace)) }

// S3Host is the address of the zones in this region.
func (p Place) S3Host() string { return p.S3Region() + "-s3.storage.bunnycdn.com" }

// S3Region is the name of the region in a signature.
func (p Place) S3Region() string { return strings.ToLower(p.Code()) }

// S3Port tells if endpoint is a stand-in: the address of the zones with a port.
func (p Place) S3Port(endpoint string) bool {
	port, ok := strings.CutPrefix(endpoint, p.S3Host()+":")
	return ok && s3Port.MatchString(port)
}

var s3Port = regexp.MustCompile(`^[0-9]{1,5}\z`)
