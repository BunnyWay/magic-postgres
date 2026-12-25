package backup

import (
	"fmt"
	"regexp"
	"strings"
)

// Output is one complete run of the backup tool.
type Output struct {
	// Exit is not zero if the tool failed, did not start, or did not end.
	Exit           int
	Stdout, Stderr []byte
}

// Format shows only the exit code. The text of the tool can have details of
// the storage, so it must not go into a log by accident.
func (o Output) Format(f fmt.State, _ rune) { fmt.Fprintf(f, "backup tool: exit %d", o.Exit) }

// failed tells if the run does not count as an answer.
func (o Output) failed() bool { return o.Exit != 0 || strings.Contains(string(o.Stderr), "ERROR:") }

// reason describes a run that failed, without a text of the tool.
func (o Output) reason() string {
	if f := classify(string(o.Stdout) + "\n" + string(o.Stderr)); f != FailureUnknown {
		return f.String()
	}
	return fmt.Sprintf("the backup tool reports the error %d", o.Exit)
}

// Failure is the reason why an answer is missing.
type Failure int

const (
	// FailureUnknown is the zero value. Nobody may read it as "no backup".
	FailureUnknown Failure = iota
	// FailureTemporary is the only one that time can repair.
	FailureTemporary
	FailureDenied
	// FailurePassphrase means a wrong passphrase, or one that is missing.
	FailurePassphrase
	FailureCertificate
	// FailureAddress means that the name of the server does not exist.
	FailureAddress
	// FailureZone means that the storage zone does not exist, or not yet. It never
	// means that there is no backup.
	FailureZone
)

func (f Failure) String() string {
	switch f {
	case FailureTemporary:
		return "S3 does not answer"
	case FailureDenied:
		return "S3 refuses the key"
	case FailurePassphrase:
		return "the passphrase does not match the backup"
	case FailureCertificate:
		return "the certificate of S3 is not valid"
	case FailureAddress:
		return "the address of S3 does not exist"
	case FailureZone:
		return "the storage zone does not exist"
	}
	return "the reason is not known"
}

// Retry tells if it is safe and useful to ask again.
func (f Failure) Retry() bool { return f == FailureTemporary }

// evidence has the most important reason first. The texts are those of
// pgBackRest 2.60.2. TestToolFailures in test/image gets them from the real tool.
// If one changes, the result is FailureUnknown, so the image refuses and does
// not guess.
var evidence = []struct {
	failure Failure
	text    *regexp.Regexp
}{
	{FailureDenied, regexp.MustCompile(`HTTP request failed with (401|403)\b`)},
	// The tool uses its word CryptoError for a certificate and for a passphrase, so
	// that word alone proves nothing.
	{FailureCertificate, regexp.MustCompile(`unable to verify certificate|unable to find hostname .* in certificate`)},
	// With a different passphrase, the tool reads random bytes. Usually, it then
	// complains about the format, and not about the encryption.
	{FailurePassphrase, regexp.MustCompile(`cipher header invalid|is or was the repo encrypted|key/value found outside of section at line 1\b`)},
	{FailureAddress, regexp.MustCompile(`Name or service not known`)},
	// A 404 without this code can have a different reason.
	{FailureZone, regexp.MustCompile(`(?s)HTTP request failed with 404\b.*<Code>NoSuchBucket</Code>`)},
	// The tool shows a status that it tried again in a different form.
	{FailureTemporary, regexp.MustCompile(`\[(408|429|500|502|503|504)\] [A-Z]|unable to connect to |timeout connecting to |Temporary failure in name resolution|unexpected eof while reading line|timeout after \d+ms waiting for (read|write)|unable to push WAL file .* asynchronously after `)},
}

func classify(text string) Failure {
	for _, e := range evidence {
		if e.text.MatchString(text) {
			return e.failure
		}
	}
	return FailureUnknown
}
