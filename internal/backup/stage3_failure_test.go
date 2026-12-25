package backup

import (
	"fmt"
	"strings"
	"testing"
)

// The texts are from pgBackRest 2.60.2 and the S3 stand-in.
func TestClassify(t *testing.T) {
	for text, want := range map[string]Failure{
		"":                            FailureUnknown,
		"ERROR: [103]: something new": FailureUnknown,
		"ERROR: [039]: HTTP request failed with 403 (Forbidden):\n*** Path/Query ***:\nGET /zone/": FailureDenied,
		"[ProtocolError] HTTP request failed with 401 (Unauthorized):":                             FailureDenied,
		"HTTP request failed with 404 (Not Found)":                                                 FailureUnknown,
		"HTTP request failed with 301 (Moved Permanently)":                                         FailureUnknown,

		"ERROR: [101]: [503] Service Unavailable\n[ServiceError] on 12 retries from 107-60001ms: [503] Service Unavailable": FailureTemporary,
		"[ServiceError] [500] Internal Server Error":                                                                       FailureTemporary,
		"ERROR: [101]: [429] Too Many Requests":                                                                            FailureTemporary,
		"ERROR: [101]: [501] Not Implemented":                                                                              FailureUnknown,
		"ERROR: [042]: unexpected eof while reading line":                                                                  FailureTemporary,
		"timeout after 5000ms waiting for read from 'host:443'":                                                            FailureTemporary,
		"unable to connect to 'host:443 (10.0.0.1)': [111] Connection refused":                                             FailureTemporary,
		"timeout connecting to 'host:443'":                                                                                 FailureTemporary,
		"unable to get address for 'host': [-3] Temporary failure in name resolution":                                      FailureTemporary,
		"unable to get address for 'host': [-2] Name or service not known":                                                 FailureAddress,
		"HTTP request failed with 404 (Not Found):\n*** Response Content ***:\n<Error><Code>NoSuchBucket</Code></Error>":   FailureZone,
		"HTTP request failed with 404 (Not Found):\n*** Path/Query ***:\nGET /zone/?prefix=NoSuchBucket":                   FailureUnknown,
		"ERROR: [082]: unable to push WAL file '000000010000000000000108' to the archive asynchronously after 5 second(s)": FailureTemporary,

		"CryptoError: cipher header invalid\nHINT: is or was the repo encrypted?":                      FailurePassphrase,
		"CryptoError: unable to flush\nHINT: is or was the repo encrypted?":                            FailurePassphrase,
		"[FormatError] x\nFormatError: key/value found outside of section at line 1: Salted__\xb0\xc2": FailurePassphrase,
		"CryptoError: something new": FailureUnknown,
		"[CryptoError] unable to verify certificate presented by 'host:443 (10.0.0.1)': [18] self-signed certificate": FailureCertificate,
		"unable to find hostname 'host' in certificate common name or subject alternative names":                      FailureCertificate,
		// A second reason that time does not repair is stronger.
		"[503] Service Unavailable\nHTTP request failed with 403 (Forbidden)":  FailureDenied,
		"timeout connecting to 'host:443'\nCryptoError: cipher header invalid": FailurePassphrase,
	} {
		if got := classify(text); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

func TestOnlyTemporaryFailuresRetry(t *testing.T) {
	for f, want := range map[Failure]bool{
		FailureUnknown: false, FailureDenied: false, FailurePassphrase: false, FailureCertificate: false, FailureAddress: false, FailureZone: false,
		FailureTemporary: true, Failure(99): false,
	} {
		if f.Retry() != want {
			t.Errorf("%v: %v", f, !want)
		}
	}
}

func TestOutputDoesNotShowItsText(t *testing.T) {
	o := Output{Exit: 41, Stdout: []byte("hidden-a"), Stderr: []byte("hidden-b")}
	text := fmt.Sprintf("%v %+v %#v %s %x", o, &o, o, o, o)
	if strings.Contains(text, "hidden") || strings.Contains(text, "68696464656e") || !strings.Contains(text, "exit 41") {
		t.Error("the text of the tool appears, or the exit code does not")
	}
}
