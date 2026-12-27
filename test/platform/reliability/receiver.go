package reliability

import (
	"context"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

// The receiver of the webhook is a second app with the image of the test, because its
// digest is proven, and it has Perl. The command replaces the program of the image. The
// CDN gives the valid certificate, and talks HTTP to the container.

const (
	hookPort = 8080
	// listen answers 200 only for a correct event on the secret path. It keeps five words
	// for each event, and its body as hex, but never the address. It must not have a
	// dollar sign with a bracket: the platform could replace it.
	listen = `use strict; use IO::Socket::IP; use JSON::PP; use POSIX "strftime";
my $path = $ENV{HOOK_PATH} // ""; length($path) > 31 or die "no path";
my %o = (LocalPort => 8080, Listen => 64, ReuseAddr => 1);
my $s = IO::Socket::IP->new(%o, LocalHost => "::", V6Only => 0) || IO::Socket::IP->new(%o, LocalHost => "0.0.0.0") or die "no port";
open(my $list, ">>", "/tmp/events") or die "no list"; $list->autoflush(1);
$SIG{PIPE} = "IGNORE"; $SIG{ALRM} = sub { die "late" };
while (1) {
  my $c = $s->accept or next;
  my $code = 404;
  eval {
    alarm 5;
    my ($in, $body) = ("", "");
    my $more = sub { length($in) < 65536 && sysread($c, $in, 8192, length $in) or die "cut" };
    $more->() until $in =~ s/^(.*?)\r\n\r\n//s;
    my $head = $1;
    die "path" unless $head =~ m{^POST /\Q$path\E HTTP/1};
    $code = 400;
    if ($head =~ /^transfer-encoding: *chunked/im) {
      while (1) {
        $more->() until $in =~ s/^([0-9a-f]{1,4})[^\r\n]*\r\n//i;
        my $n = hex $1 or last;
        $more->() while length($in) < $n + 2;
        $body .= substr($in, 0, $n); substr($in, 0, $n + 2) = "";
        die "long" if length($body) > 65536;
      }
    } else {
      my ($n) = $head =~ /^content-length: *([0-9]{1,5})\r?$/im or die "length";
      $more->() while length($in) < $n;
      $body = substr($in, 0, $n);
    }
    my $e = decode_json($body);
    my @w = map { $e->{$_} // "" } qw(event code id time);
    die "form" unless "@w" =~ /^[a-z_]{1,40} MP[0-9]{3} [A-Za-z0-9]{8,64} [0-9TZ:.+-]{20,40}\z/;
    print $list join(" ", @w, strftime("%Y-%m-%dT%H:%M:%SZ", gmtime), unpack("H*", $body)), "\n" or die "full";
    $code = 200;
  };
  alarm 0;
  eval { alarm 5; syswrite($c, "HTTP/1.1 $code X\r\nContent-Length: 0\r\nConnection: close\r\n\r\n") };
  alarm 0;
  close $c;
}`
	eventsScript = `tail -n 1000 /tmp/events`
)

// hookSettings returns bunny.jsonc of the receiver. In this file, ssl is about the way
// from the CDN to the container, and not about the public address.
func hookSettings(l *Ledger) ([]byte, []string, error) {
	text, err := File(l.Hook.Name, l.Config.Region, object{receiver: object{"image": l.Config.Image, "registry": l.Config.Registry,
		"command":   []string{"tini", "--", "gosu", "postgres", "perl", "-e", listen},
		"env":       map[string]string{"HOOK_PATH": "SECRET_HOOK_PATH"},
		"endpoints": []object{{"type": "cdn", "ssl": false, "ports": []object{{"public": 443, "container": hookPort}}}}}})
	return text, []string{"SECRET_HOOK_PATH"}, err
}

var (
	publicHost = regexp.MustCompile(`^[a-z0-9-]{1,63}(\.[a-z0-9-]{1,63})+\z`)
	localHost  = regexp.MustCompile(`^\[[0-9a-f:]+\]:[0-9]{1,5}\z`)
)

// receive starts the receiver, and returns the address of the webhook. The address is a
// secret, because everybody with it can send events.
func (d *Driver) receive(ctx context.Context) (url string, err error) {
	settings, names, err := hookSettings(d.Book)
	if err != nil {
		return "", err
	}
	path := base.RandomHex(24)
	if err := d.Private(hookDir, settings, names, map[string]string{"SECRET_HOOK_PATH": path}); err != nil {
		return "", err
	}
	defer os.RemoveAll(filepath.Join(d.dir, hookDir))
	if err := d.Create(ctx, d.Book.Hook, hookDir, d.deployArgs(receiver)); err != nil {
		return "", err
	}
	var host string
	if err := d.Until(ctx, d.Time.Ready, "ready receiver", func() (_ bool, err error) {
		if host, err = d.hooked(ctx); err == nil {
			_, err = d.received(ctx)
		}
		return true, err
	}); err != nil {
		return "", err
	}
	d.Hide(host)
	return "https://" + host + "/" + path, nil
}

// bare proves an exact app with one container and only its planned volumes: ID, name, digest,
// registry, region, and one pod. It returns the pod.
func (d *Driver) bare(ctx context.Context, r *Resource, container string) (pod string, err error) {
	status, pod, show, err := d.shown(ctx, r, container)
	if err == nil && (status != "active" || pod == "") {
		err = platform.Plain(r.Name + " does not run as planned")
	}
	if err == nil {
		err = base.Proves(d.Book.Config.Region, show, pod)
	}
	return pod, err
}

// shown is bare for an app with any status and any number of instances. Without exactly one
// pod, the pod is empty. show is the answer, for the proof of the region.
func (d *Driver) shown(ctx context.Context, r *Resource, container string) (status, pod string, show []byte, err error) {
	if there, err := d.Find(ctx, r); err != nil || !there {
		return "", "", nil, errors.Join(err, platform.Plain(r.Name+" is not in the list"))
	}
	reply, err := d.Read(ctx, platform.ShowApp, r)
	if err != nil {
		return "", "", nil, err
	}
	var app struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Status     string `json:"status"`
		Containers []struct {
			Name     string `json:"name"`
			Digest   string `json:"imageDigest"`
			Registry string `json:"imageRegistryId"`
		} `json:"containerTemplates"`
		Instances []struct {
			Pod string `json:"podId"`
		} `json:"containerInstances"`
	}
	if json.Unmarshal(reply.Out, &app) != nil {
		return "", "", nil, platform.Plain("apps show does not have the known form")
	}
	if app.ID != r.ID || app.Name != r.Name {
		return "", "", nil, stop("the platform shows a different app")
	}
	_, digest, _ := strings.Cut(d.Book.Config.Image, "@")
	if len(app.Containers) != 1 || app.Containers[0].Name != container || app.Containers[0].Digest != digest || app.Containers[0].Registry != d.Book.Config.Registry {
		return "", "", nil, platform.Plain(r.Name + " does not run as planned")
	}
	if len(app.Instances) == 1 && platform.IsWord(app.Instances[0].Pod) {
		pod = app.Instances[0].Pod
	}
	_, _, err = d.Volumes(ctx, r)
	return app.Status, pod, reply.Out, err
}

// hooked proves the exact receiver, with one endpoint of the CDN. It returns the public
// name.
func (d *Driver) hooked(ctx context.Context) (host string, err error) {
	r := d.Book.Hook
	pod, err := d.bare(ctx, r, receiver)
	if err != nil {
		return "", err
	}
	reply, err := d.Read(ctx, platform.ListEndpoints, r)
	if err != nil {
		return "", err
	}
	var endpoints []struct {
		Type string `json:"type"`
		Host string `json:"host"`
	}
	if json.Unmarshal(reply.Out, &endpoints) != nil || len(endpoints) != 1 || !strings.EqualFold(endpoints[0].Type, "cdn") {
		return "", platform.Plain("the receiver does not have exactly one endpoint of the CDN")
	}
	host = endpoints[0].Host
	if !publicHost.MatchString(host) && (d.Class == ClassPlatform || !localHost.MatchString(host)) {
		return "", platform.Plain("the public name of the receiver does not have the known form")
	}
	r.Pod = pod
	return host, d.Save()
}

// Event is what the receiver keeps of one call.
type Event struct {
	Name     string    `json:"event"`
	Code     string    `json:"code"`
	ID       string    `json:"id"`
	Time     time.Time `json:"time"`
	Received time.Time `json:"received"`
	// Body is the complete call, after the search for secrets.
	Body jsontext.Value `json:"body"`
}

// received returns the list of the receiver.
func (d *Driver) received(ctx context.Context) (list []Event, err error) {
	out, err := d.inside(ctx, receiver, "events", eventsScript)
	if err != nil {
		return nil, err
	}
	for l := range strings.Lines(out) {
		unknown := platform.Plain("the list of the receiver does not have the known form")
		w := strings.Fields(l)
		if len(w) != 6 || d.Leaks(l) {
			return nil, unknown
		}
		body, err := hex.DecodeString(w[5])
		if err != nil || !jsontext.Value(body).IsValid() {
			return nil, unknown
		}
		if d.Leaks(string(body)) {
			return nil, stop("an event of the webhook has a secret")
		}
		e := Event{Name: w[0], Code: w[1], ID: w[2], Body: body}
		var err1, err2 error
		e.Time, err1 = time.Parse(time.RFC3339, w[3])
		e.Received, err2 = time.Parse(time.RFC3339, w[4])
		if err1 != nil || err2 != nil {
			return nil, unknown
		}
		list = append(list, e)
	}
	return list, nil
}
