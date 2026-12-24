package alerts

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

// call is the body of one webhook call. The names of its fields never change.
type call struct {
	// ID is the same in each try, so the target can find a call that came twice.
	ID    string            `json:"id"`
	Time  time.Time         `json:"time"`
	Name  string            `json:"event"`
	Code  string            `json:"code"`
	Level message.Level     `json:"level"`
	What  string            `json:"message"`
	Facts map[string]string `json:"facts,omitempty"`
}

// hidden replaces a reason that the image cannot prove to be safe.
const hidden = "The reason is only in the log."

// reasonFact is the only fact with free text.
const reasonFact = "reason"

var (
	names  = regexp.MustCompile(`^[a-z][a-z_]{0,63}$`)
	number = regexp.MustCompile(`^[0-9]{1,19}$`).MatchString
	file   = regexp.MustCompile(`^[0-9A-F]{24}$`).MatchString
	backup = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}F(_[0-9]{8}-[0-9]{6}[DI])?$`).MatchString
)

// forms has each fact that can leave the image, with its form. All other facts
// stay in the log, so a new fact needs a decision here.
var forms = map[string]func(string) bool{
	"files": number, "bytes": number, "free": number, "total": number, "waiting": number,
	"oldest": moment, "next": moment, "since": moment, "found": moment, "until": moment,
	"from": file, "to": file,
	"backup":   backup,
	"type":     regexp.MustCompile(`^(full|diff|incr)$`).MatchString,
	reasonFact: plain,
}

func moment(v string) bool {
	_, err := time.Parse(time.RFC3339, v)
	return err == nil || v == "unknown"
}

// plain accepts one short line without an address or a key.
func plain(v string) bool {
	return v != "" && len(v) <= 300 && utf8.ValidString(v) && !strings.ContainsFunc(v, unicode.IsControl) &&
		!strings.Contains(v, "://") && !strings.Contains(v, "-----")
}

// catalogue finds a message by its code.
var catalogue = sync.OnceValue(func() map[string]message.Message {
	all := map[string]message.Message{}
	for _, m := range message.All {
		all[m.Code] = m
	}
	return all
})

// body returns the JSON of an event. The text and the level come from the
// catalogue, so only the facts can have a value from outside. It is not ok if
// the image does not know the event.
func body(e message.Event, id string, s *secrets) (content []byte, ok bool) {
	m, known := catalogue()[e.Code]
	if !known || !names.MatchString(e.Name) {
		return nil, false
	}
	c := call{ID: id, Time: e.Time.UTC(), Name: e.Name, Code: m.Code, Level: m.Level, What: m.What, Facts: map[string]string{}}
	for key, value := range e.Facts {
		form, known := forms[key]
		switch {
		case !known:
		case form(value) && !s.in(value):
			c.Facts[key] = value
		case key == reasonFact:
			c.Facts[key] = hidden
		}
	}
	content, err := json.Marshal(c)
	return content, err == nil
}

// secrets are texts that never leave the image. They are the second protection:
// the first one is that nobody puts a secret into an event.
type secrets struct {
	lock sync.RWMutex
	list []string
}

// add also takes each long line of a secret, and its forms inside a URL.
func (s *secrets) add(values ...string) {
	s.lock.Lock()
	defer s.lock.Unlock()
	for _, v := range values {
		v = strings.TrimSpace(v)
		parts := []string{v}
		for line := range strings.Lines(v) {
			if line = strings.TrimSpace(line); len(line) >= 8 {
				parts = append(parts, line)
			}
		}
		for _, p := range parts {
			if p != "" {
				s.list = append(s.list, strings.ToLower(p), strings.ToLower(url.QueryEscape(p)), strings.ToLower(url.PathEscape(p)))
			}
		}
	}
}

func (s *secrets) in(text string) bool {
	s.lock.RLock()
	defer s.lock.RUnlock()
	text = strings.ToLower(text)
	for _, secret := range s.list {
		if strings.Contains(text, secret) {
			return true
		}
	}
	return false
}
