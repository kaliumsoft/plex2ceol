// Package renderertest is a fake Denon MediaRenderer for tests.
package renderertest

import (
	"bufio"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// Fake holds the state of the device. Use Set and Get to access it.
type Fake struct {
	Server  *httptest.Server
	Control net.Listener // the Denon control port; close it to refuse connections
	mu      sync.Mutex
	State
}

type State struct {
	Transport     string
	URI, Metadata string
	Position      string // H:MM:SS
	Volume        string
	Calls         []string // SOAP actions that change something
	Polls         int      // GetTransportInfo calls
	Seek          string

	FailSetURI bool   // answer SetAVTransportURI with a fault
	IgnorePlay bool   // accept Play but never start
	StaleURI   string // when set, reported instead of the real URI
	Down       bool   // drop every connection
	// OtherInput makes SetVolume succeed without effect, as on a non-network input.
	OtherInput   bool
	ControlConns int // connections to the control port; its commands appear in Calls
	// DropIdle closes each connection after its first action without saying so.
	// The close lands when the client next uses it, so the race always happens.
	DropIdle bool
	// Hold, when set, runs before an action is answered, without the lock.
	Hold func(action string)
}

// Host is the address for CEOL_HOST.
func (f *Fake) Host() string { return strings.TrimPrefix(f.Server.URL, "http://") }

func (f *Fake) Set(change func(*State)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.State)
}

func (f *Fake) Get() State {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.State
	s.Calls = slices.Clone(s.Calls)
	return s
}

// Count is the number of calls of an action.
func (f *Fake) Count(action string) (n int) {
	for _, c := range f.Get().Calls {
		if c == action {
			n++
		}
	}
	return n
}

func New(t testing.TB) *Fake {
	f := &Fake{State: State{Transport: "NO_MEDIA_PRESENT", Position: "0:00:00", Volume: "20"}}
	f.Server = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	f.Server.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, actionsKey{}, new(atomic.Int32))
	}
	f.Server.Start()
	t.Cleanup(f.Server.Close)
	var err error
	if f.Control, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Control.Close() })
	go f.control()
	return f
}

// actionsKey holds the number of actions received on one connection.
type actionsKey struct{}

// control answers the only command the app sends, MVnn.
func (f *Fake) control() {
	for {
		conn, err := f.Control.Accept()
		if err != nil {
			return
		}
		f.Set(func(s *State) { s.ControlConns++ })
		line, err := bufio.NewReader(conn).ReadString('\r')
		if value, ok := strings.CutPrefix(strings.TrimSuffix(line, "\r"), "MV"); err == nil && ok {
			f.Set(func(s *State) {
				s.Calls = append(s.Calls, "MV"+value)
				s.Volume = strings.TrimPrefix(value, "0")
			})
			io.WriteString(conn, line)
		}
		conn.Close()
	}
}

const description = `<?xml version="1.0"?>
<root xmlns="urn:schemas-upnp-org:device-1-0"><device>
<deviceType>urn:schemas-denon-com:device:AiosDevice:1</deviceType><friendlyName>AIOS</friendlyName><manufacturer>Denon</manufacturer>
<deviceList><device>
<deviceType>urn:schemas-upnp-org:device:MediaRenderer:1</deviceType><friendlyName>Denon CEOL</friendlyName><manufacturer>Denon</manufacturer>
<serviceList>
<service><serviceType>urn:schemas-upnp-org:service:AVTransport:1</serviceType><controlURL>/av</controlURL></service>
<service><serviceType>urn:schemas-upnp-org:service:RenderingControl:1</serviceType><controlURL>/rc</controlURL></service>
</serviceList></device></deviceList></device></root>`

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	s := f.Get()
	if s.Down {
		panic(http.ErrAbortHandler)
	}
	if r.Method == http.MethodGet {
		if r.URL.Path != "/upnp/desc/aios_device/aios_device.xml" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, description)
		return
	}
	if r.Context().Value(actionsKey{}).(*atomic.Int32).Add(1) > 1 && s.DropIdle {
		panic(http.ErrAbortHandler)
	}
	_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
	var in struct {
		Body struct {
			Action struct {
				CurrentURI, CurrentURIMetaData, Target, DesiredVolume string
			} `xml:",any"`
		}
	}
	if err := xml.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	args := in.Body.Action
	if s.Hold != nil {
		s.Hold(action)
	}

	out, fault := "", false
	f.Set(func(s *State) {
		if !strings.HasPrefix(action, "Get") {
			s.Calls = append(s.Calls, action)
		}
		switch action {
		case "SetAVTransportURI":
			if fault = s.FailSetURI; !fault {
				s.URI, s.Metadata, s.Transport, s.Position = args.CurrentURI, args.CurrentURIMetaData, "STOPPED", "0:00:00"
			}
		case "Play":
			if !s.IgnorePlay {
				s.Transport = "PLAYING"
			}
		case "Pause":
			s.Transport = "PAUSED_PLAYBACK"
		case "Stop":
			s.Transport = "STOPPED"
		case "Seek":
			s.Seek, s.Position = args.Target, args.Target
		case "SetVolume":
			if !s.OtherInput {
				s.Volume = args.DesiredVolume
			}
		case "GetTransportInfo":
			s.Polls++
			out = "<CurrentTransportState>" + s.Transport + "</CurrentTransportState><CurrentTransportStatus>OK</CurrentTransportStatus><CurrentSpeed>1</CurrentSpeed>"
		case "GetPositionInfo":
			uri := s.URI
			if s.StaleURI != "" {
				uri = s.StaleURI
			}
			out = "<Track>1</Track><TrackDuration>NOT_IMPLEMENTED</TrackDuration><TrackURI>" + uri + "</TrackURI><RelTime>" + s.Position + "</RelTime>"
		case "GetVolume":
			out = "<CurrentVolume>" + s.Volume + "</CurrentVolume>"
		}
	})
	body := fmt.Sprintf("<u:%sResponse xmlns:u=\"urn:x\">%s</u:%sResponse>", action, out, action)
	if fault {
		w.WriteHeader(http.StatusInternalServerError)
		body = "<s:Fault><faultcode>s:Client</faultcode><faultstring>UPnPError</faultstring><detail><UPnPError><errorCode>714</errorCode><errorDescription>Illegal MIME-type</errorDescription></UPnPError></detail></s:Fault>"
	}
	fmt.Fprintf(w, `<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body>%s</s:Body></s:Envelope>`, body)
}
