// Package renderer controls a UPnP MediaRenderer.
package renderer

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/huin/goupnp"
	"github.com/huin/goupnp/dcps/av1"
	"github.com/huin/goupnp/httpu"
	"github.com/huin/goupnp/soap"
	"github.com/huin/goupnp/ssdp"
)

const (
	mediaRenderer   = "urn:schemas-upnp-org:device:MediaRenderer:1"
	descriptionPath = "/upnp/desc/aios_device/aios_device.xml"
	callTimeout     = 5 * time.Second
)

// soapTransport opens a connection per call and uses no proxy. The CEOL drops
// idle connections, Go does not retry a POST on one, and retrying Play or Seek
// blindly is not safe.
var soapTransport = &http.Transport{DisableKeepAlives: true}

type Device struct {
	Name    string
	Address string // host:port of the description
	Control string // host:port of the Denon control protocol

	av *av1.AVTransport1
	rc *av1.RenderingControl1
}

// Connect reads the description of the Denon at hostport.
func Connect(ctx context.Context, hostport string) (*Device, error) {
	d, _, err := open(ctx, &url.URL{Scheme: "http", Host: hostport, Path: descriptionPath})
	return d, err
}

// Discover finds a Denon MediaRenderer with SSDP.
func Discover(ctx context.Context) (*Device, error) {
	responses, err := search(ctx)
	if err != nil {
		return nil, err
	}
	return choose(ctx, responses)
}

// search asks on every interface: the default route need not lead to the renderer.
func search(ctx context.Context) ([]*http.Response, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		responses []*http.Response
		errs      []error
	)
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok || ipnet.IP.To4() == nil {
				continue
			}
			wg.Go(func() {
				var found []*http.Response
				hc, err := httpu.NewHTTPUClientAddr(ipnet.IP.String())
				if err == nil {
					defer hc.Close()
					found, err = ssdp.RawSearch(sctx, hc, mediaRenderer, 3)
				}
				mu.Lock()
				defer mu.Unlock()
				responses, errs = append(responses, found...), append(errs, err)
			})
		}
	}
	wg.Wait()
	// One interface failing must not hide the answers from another.
	if len(responses) == 0 {
		return nil, errors.Join(errs...) // nil when the searches just found nothing
	}
	return responses, nil
}

// choose picks the Denon with the lowest description URL.
func choose(ctx context.Context, responses []*http.Response) (*Device, error) {
	servers := map[string]string{} // location to SERVER header
	for _, r := range responses {
		if loc, err := r.Location(); err == nil {
			servers[loc.String()] += r.Header.Get("Server")
		}
	}
	locations := make([]string, 0, len(servers))
	for l := range servers {
		locations = append(locations, l)
	}
	slices.Sort(locations)

	var found []*Device
	for _, l := range locations {
		loc, err := url.Parse(l)
		if err != nil {
			continue
		}
		d, manufacturer, err := open(ctx, loc)
		if err != nil {
			slog.Debug("skipping renderer", "location", l, "error", err)
			continue
		}
		if strings.Contains(strings.ToLower(servers[l]+" "+manufacturer), "denon") {
			found = append(found, d)
		}
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("no Denon renderer among %d SSDP answers", len(responses))
	}
	if len(found) > 1 {
		for _, d := range found {
			slog.Info("found several Denon renderers, set CEOL_HOST to choose", "name", d.Name, "address", d.Address)
		}
	}
	return found[0], nil
}

func open(ctx context.Context, loc *url.URL) (d *Device, manufacturer string, err error) {
	root, err := goupnp.DeviceByURLCtx(ctx, loc)
	if err != nil {
		return nil, "", err
	}
	d = &Device{Name: root.Device.FriendlyName, Address: loc.Host, Control: net.JoinHostPort(loc.Hostname(), "23")}
	manufacturer = root.Device.Manufacturer
	root.Device.VisitDevices(func(dev *goupnp.Device) {
		if dev.DeviceType == mediaRenderer {
			d.Name, manufacturer = dev.FriendlyName, manufacturer+" "+dev.Manufacturer
		}
	})
	av, err := av1.NewAVTransport1ClientsFromRootDevice(root, loc)
	if err != nil {
		return nil, "", err
	}
	rc, err := av1.NewRenderingControl1ClientsFromRootDevice(root, loc)
	if err != nil {
		return nil, "", err
	}
	d.av, d.rc = av[0], rc[0]
	d.av.SOAPClient.HTTPClient.Transport = soapTransport
	d.rc.SOAPClient.HTTPClient.Transport = soapTransport
	return d, manufacturer, nil
}

// LocalIP is the address of this host on the route to the device. Nothing is sent.
func (d *Device) LocalIP() (string, error) {
	conn, err := net.Dial("udp", d.Address)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).IP.String(), nil
}

func call(ctx context.Context, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return f(ctx)
}

func (d *Device) SetURI(ctx context.Context, uri string, m Metadata) error {
	return call(ctx, func(ctx context.Context) error {
		return d.av.SetAVTransportURICtx(ctx, 0, uri, m.didl(uri))
	})
}

func (d *Device) Play(ctx context.Context) error {
	return call(ctx, func(ctx context.Context) error { return d.av.PlayCtx(ctx, 0, "1") })
}

func (d *Device) Pause(ctx context.Context) error {
	return call(ctx, func(ctx context.Context) error { return d.av.PauseCtx(ctx, 0) })
}

func (d *Device) Stop(ctx context.Context) error {
	return call(ctx, func(ctx context.Context) error { return d.av.StopCtx(ctx, 0) })
}

func (d *Device) Seek(ctx context.Context, seconds int) error {
	return call(ctx, func(ctx context.Context) error {
		return d.av.SeekCtx(ctx, 0, "REL_TIME", clock(seconds))
	})
}

// State is the UPnP transport state, such as PLAYING.
func (d *Device) State(ctx context.Context) (state string, err error) {
	err = call(ctx, func(ctx context.Context) error {
		state, _, _, err = d.av.GetTransportInfoCtx(ctx, 0)
		return err
	})
	return state, err
}

// Position returns the current URI and times in seconds, 0 when unknown.
func (d *Device) Position(ctx context.Context) (uri string, position, duration int, err error) {
	// Only the needed fields: the generated method fails on a non-numeric counter.
	out := struct{ TrackDuration, TrackURI, RelTime string }{}
	err = call(ctx, func(ctx context.Context) error {
		return d.av.SOAPClient.PerformActionCtx(ctx, av1.URN_AVTransport_1, "GetPositionInfo",
			&struct{ InstanceID string }{"0"}, &out)
	})
	return out.TrackURI, seconds(out.RelTime), seconds(out.TrackDuration), err
}

func (d *Device) Volume(ctx context.Context) (volume int, err error) {
	err = call(ctx, func(ctx context.Context) error {
		v, err := d.rc.GetVolumeCtx(ctx, 0, "Master")
		volume = int(v)
		return err
	})
	return volume, err
}

var errVolumeUnchanged = errors.New("volume unchanged")

// SetVolume returns nil only once the device reports the wanted volume.
//
// On a non-network input such as Optical the CEOL answers a UPnP SetVolume
// with success and ignores it, but still obeys its control port.
func (d *Device) SetVolume(ctx context.Context, volume int) error {
	setErr := call(ctx, func(ctx context.Context) error {
		return d.rc.SetVolumeCtx(ctx, 0, "Master", uint16(volume))
	})
	if v, err := d.Volume(ctx); err == nil && v == volume {
		return nil
	}
	var sendErr error
	// Denon reads three digits as half steps (100 would be 10.0) and ends at 98.
	if volume <= 98 {
		sendErr = d.command(ctx, fmt.Sprintf("MV%02d\r", volume))
	}
	for try := 1; ; try++ {
		v, err := d.Volume(ctx)
		if err == nil && v == volume {
			return nil
		}
		if try == 8 { // about 2 s
			if err == nil {
				err = errVolumeUnchanged
			}
			return errors.Join(err, setErr, sendErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// command sends one line of the Denon control protocol.
func (d *Device) command(ctx context.Context, line string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := new(net.Dialer).DialContext(ctx, "tcp", d.Control)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	if _, err := io.WriteString(conn, line); err != nil {
		return err
	}
	// Closing at once can lose the command, so wait a moment for the answer.
	conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	conn.Read(make([]byte, 64))
	return nil
}

// IsFault reports whether the device answered with an error, as opposed to not answering.
func IsFault(err error) bool {
	var f *soap.SOAPFaultError
	return errors.As(err, &f)
}

// Reason is the text of an error for a user.
func Reason(err error) string {
	if errors.Is(err, errVolumeUnchanged) {
		return "the CEOL did not change its volume"
	}
	var f *soap.SOAPFaultError
	if errors.As(err, &f) {
		u := f.Detail.UPnPError
		return fmt.Sprintf("the CEOL refused (UPnP error %d %s)", u.Errorcode, u.ErrorDescription)
	}
	return "the CEOL did not answer"
}

// Metadata describes a track to the device.
type Metadata struct {
	Title, Artist, Album, ArtURL, Mime string
	Duration                           int // seconds
}

func (m Metadata) didl(uri string) string {
	var b strings.Builder
	esc := func(s string) { xml.EscapeText(&b, []byte(s)) }
	elem := func(name, value string) {
		b.WriteString("<" + name + ">")
		esc(value)
		b.WriteString("</" + name + ">")
	}
	b.WriteString(`<DIDL-Lite xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/" ` +
		`xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/">` +
		`<item id="0" parentID="-1" restricted="1">`)
	elem("dc:title", m.Title)
	elem("dc:creator", m.Artist)
	elem("upnp:artist", m.Artist)
	elem("upnp:album", m.Album)
	elem("upnp:albumArtURI", m.ArtURL)
	elem("upnp:class", "object.item.audioItem.musicTrack")
	b.WriteString(`<res protocolInfo="http-get:*:`)
	esc(m.Mime)
	b.WriteString(`:*"`)
	if m.Duration > 0 {
		b.WriteString(` duration="` + clock(m.Duration) + `"`)
	}
	b.WriteString(">")
	esc(uri)
	b.WriteString("</res></item></DIDL-Lite>")
	return b.String()
}

func clock(s int) string { return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60) }

// seconds parses H:MM:SS[.fff]; anything else, such as NOT_IMPLEMENTED, is 0.
func seconds(s string) int {
	s, _, _ = strings.Cut(s, ".")
	total := 0
	for part := range strings.SplitSeq(s, ":") {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return 0
		}
		total = total*60 + n
	}
	return total
}
