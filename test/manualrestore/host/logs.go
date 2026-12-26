package host

import (
	"encoding/json/v2"
	"errors"
	"regexp"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// The log of an app is on the platform. A search finds entries of any form, and they can
// have secrets, so only LogTexts gives them to a caller.

const (
	// LogLimit is the largest number of entries in an answer.
	LogLimit = 100
	// AnyRefusal finds each reason why the image does not start.
	AnyRefusal = "REFUSED"
	// ApprovalName is the setting that permits one restore.
	ApprovalName = "RESTORE_APPROVAL"
)

var (
	// logLine wants the start of a message. Other lines also name codes.
	logLine  = regexp.MustCompile(`\[magic\] (INFO|WARNING|ERROR|REFUSED) (MP[0-9]{3}):`)
	approval = regexp.MustCompile(`\[magic\] - The setting is ` + ApprovalName + `=([A-Za-z0-9][A-Za-z0-9_-]{0,62})/([A-Za-z0-9][A-Za-z0-9_-]{0,62})/([A-Z2-7]{26})(?:\s|\z)`)
)

// ErrOtherApproval is final: nobody may use an approval of this log.
var ErrOtherApproval = errors.New("the log shows a second approval, or one for a different app or backup name")

// logItems returns the entries of an answer. An answer without a list is an error, and
// never a zero.
func logItems(answer []byte) ([]any, error) {
	var body struct {
		Items *[]any `json:"items"`
	}
	if json.Unmarshal(answer, &body) != nil || body.Items == nil {
		return nil, platform.Plain("log: the answer has no list with the name items")
	}
	return *body.Items, nil
}

// LogCodes counts the entries for each code. The word is a code, or AnyRefusal. An answer
// that can be cut is an error.
func LogCodes(answer []byte, word string) (map[string]int, error) {
	list, err := logItems(answer)
	if err != nil {
		return nil, err
	}
	found := map[string]int{}
	hits := 0
	for _, item := range list {
		seen := map[string]bool{}
		texts(item, func(s string) {
			for _, m := range logLine.FindAllStringSubmatch(s, -1) {
				if word == m[2] || word == AnyRefusal && m[1] == AnyRefusal {
					seen[m[2]] = true
				}
			}
		})
		for c := range seen {
			found[c]++
			hits++
		}
	}
	if hits == 0 && len(list) >= LogLimit {
		return nil, platform.Plain("log: the answer is full of other lines, so it can hide " + word)
	}
	return found, nil
}

// LogApproval returns the only approval in an answer, or an empty text. It must be for
// exactly this app and this backup name.
func LogApproval(answer []byte, app, place string) (string, error) {
	found, other := "", false
	err := LogTexts(answer, func(s string) {
		for _, m := range approval.FindAllStringSubmatch(s, -1) {
			value := m[1] + "/" + m[2] + "/" + m[3]
			other = other || m[1] != app || m[2] != place || found != "" && found != value
			found = value
		}
	})
	if err != nil {
		return "", err
	}
	if other {
		return "", ErrOtherApproval
	}
	return found, nil
}

// LogTexts gives each text of an answer to use. They can have secrets.
func LogTexts(answer []byte, use func(string)) error {
	list, err := logItems(answer)
	texts(list, use)
	return err
}

func texts(v any, use func(string)) {
	switch v := v.(type) {
	case string:
		use(v)
	case []any:
		for _, x := range v {
			texts(x, use)
		}
	case map[string]any:
		for _, x := range v {
			texts(x, use)
		}
	}
}
