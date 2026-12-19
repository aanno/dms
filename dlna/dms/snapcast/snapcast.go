// Package snapcast offers audio items as Snapcast sessions, for synchronized
// multiroom playback: a dms.Representation (protocol: docs/dlna/dlna-snapcast-protocol.md
// in gstreamer-snapcast-rs).
//
// A renderer that can play Snapcast sessions asks for an item's /res URL (HEAD or
// GET) with the transports it can play, e.g.
//
//	Accept: audio/x-snapcast-tcp, audio/x-snapcast-ws;q=0.9
//
// and gets the chosen transport's MIME type as Content-Type and, for GET, the
// session URI as one line of text. dms's core does the negotiation; any other
// request gets the media as before.
//
// With "{stream}" in the URI template, each item gets a session of its own: the GET
// asks gstreamer-snapcast-rs's Snapcast daemon to open it (daemon.go), and every
// renderer that gets the same item joins the same session. dms stays pure Go: the
// daemon runs the GStreamer helper that plays the file.
package snapcast

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/anacrolix/dms/dlna/dms"
)

// transports maps the URI scheme of a Snapcast session to the MIME type that names
// its transport in the negotiation.
var transports = map[string]string{
	"snapcast-tcp": "audio/x-snapcast-tcp", // Snapcast's binary protocol
	"snapcast-ws":  "audio/x-snapcast-ws",  // over WebSocket
}

// MimeType is the transport's MIME type for a session URI, or "".
func MimeType(uri string) string {
	scheme, _, ok := strings.Cut(uri, "://")
	if !ok {
		return ""
	}
	return transports[strings.ToLower(scheme)]
}

// opener opens an item's session; the daemon, or a fake in tests.
type opener interface {
	Open(ctx context.Context, stream, path, itemURL string) error
}

// Representation offers audio items as Snapcast sessions.
type Representation struct {
	templates []string
	sessions  opener // nil without "{stream}": something else feeds the streams
}

var _ dms.Representation = (*Representation)(nil)

// New makes the representation for the session URI templates, one per transport,
// most preferred first, e.g. "snapcast-tcp://{host}:1704/{stream}?control=1705".
// "{host}" is replaced by this machine's address (IPv4 if possible), "{stream}" by
// a stream per item, which the Snapcast daemon opens.
func New(templates []string) (*Representation, error) {
	if len(templates) == 0 {
		return nil, fmt.Errorf("no Snapcast session URI")
	}
	perItem := false
	for _, t := range templates {
		if MimeType(t) == "" {
			return nil, fmt.Errorf("not a Snapcast session URI (snapcast-tcp:// or snapcast-ws://): %q", t)
		}
		perItem = perItem || strings.Contains(t, "{stream}")
	}
	rep := &Representation{templates: templates}
	if perItem {
		port, control := ports(templates)
		if os.Getenv("GST_SNAPCAST_DAEMON") == "" {
			if _, err := exec.LookPath(daemonBinary); err != nil {
				slog.Warn("gst-snapcast-daemon isn't on PATH: sessions open only while a daemon runs", "error", err)
			}
		}
		slog.Info("snapcast sessions through the daemon", "port", port, "control", control)
		rep.sessions = &daemon{Port: port, ControlPort: control}
	}
	return rep, nil
}

// MimeTypes implements dms.Representation: the transports, in the templates' order.
func (rep *Representation) MimeTypes() (ret []string) {
	for _, t := range rep.templates {
		if mt := MimeType(t); !slices.Contains(ret, mt) {
			ret = append(ret, mt)
		}
	}
	return
}

// Offer implements dms.Representation: the session URI for audio items. A GET
// opens the item's session; a HEAD only answers.
func (rep *Representation) Offer(r *http.Request, item dms.RepresentationItem, mimeType string) ([]byte, bool, error) {
	if !strings.HasPrefix(item.MimeType, "audio/") {
		return nil, false, nil
	}
	template := ""
	for _, t := range rep.templates {
		if MimeType(t) == mimeType {
			template = t
			break
		}
	}
	if template == "" {
		return nil, false, nil
	}
	uri := strings.ReplaceAll(template, "{host}", host(r))
	if strings.Contains(uri, "{stream}") {
		stream := streamName(item.Path)
		uri = strings.ReplaceAll(uri, "{stream}", url.PathEscape(stream))
		if r.Method == http.MethodGet && rep.sessions != nil {
			// The helper runs in the daemon's working directory, not the media root.
			path, err := filepath.Abs(item.RealPath)
			if err != nil {
				return nil, false, err
			}
			itemURL := "http://" + r.Host + r.URL.RequestURI()
			if err := rep.sessions.Open(r.Context(), stream, path, itemURL); err != nil {
				// dms logs it and serves the media instead.
				return nil, false, fmt.Errorf("snapcast session %s not opened: %w", stream, err)
			}
		}
	}
	slog.Info("snapcast session offered", "path", item.Path, "method", r.Method, "uri", uri)
	return []byte(uri + "\n"), true, nil
}

// streamName is the Snapcast stream of an item's session: the same item always
// gets the same stream, so every renderer joins the same session.
func streamName(path string) string {
	sum := sha1.Sum([]byte(path))
	return "dms-" + hex.EncodeToString(sum[:6])
}

// ports are the stream and control ports of the first snapcast-tcp template
// (default 1704, and the port + 1).
func ports(templates []string) (port, control uint16) {
	port = 1704
	for _, t := range templates {
		if !strings.HasPrefix(t, "snapcast-tcp://") {
			continue
		}
		u, err := url.Parse(strings.NewReplacer("{host}", "localhost", "{stream}", "s").Replace(t))
		if err != nil {
			break
		}
		if p, err := strconv.ParseUint(u.Port(), 10, 16); err == nil {
			port = uint16(p)
		}
		if c, err := strconv.ParseUint(u.Query().Get("control"), 10, 16); err == nil {
			return port, uint16(c)
		}
		break
	}
	return port, port + 1
}

// host is the address of this machine for the session URI: the local address of
// the request, but IPv4 if the request came over IPv6 and the interface has an IPv4
// address (the Snapcast server may listen on IPv4 only).
func host(r *http.Request) string {
	addr, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			return r.Host
		}
		return host
	}
	if ip4 := tcp.IP.To4(); ip4 != nil {
		return ip4.String()
	}
	if ip4 := ipv4OfInterfaceWith(tcp.IP); ip4 != nil {
		return ip4.String()
	}
	return "[" + tcp.IP.String() + "]"
}

func ipv4OfInterfaceWith(ip net.IP) net.IP {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		var v4 net.IP
		found := false
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if ipnet.IP.Equal(ip) {
				found = true
			}
			if v4 == nil && ipnet.IP.To4() != nil {
				v4 = ipnet.IP.To4()
			}
		}
		if found {
			return v4
		}
	}
	return nil
}
