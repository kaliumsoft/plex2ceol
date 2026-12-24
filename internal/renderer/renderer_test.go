package renderer

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"plex2ceol/internal/renderer/renderertest"
)

func TestConnectAndEscapeMetadata(t *testing.T) {
	fake := renderertest.New(t)
	d, err := Connect(context.Background(), fake.Host())
	if err != nil || d.Name != "Denon CEOL" {
		t.Fatalf("device %+v, err %v", d, err)
	}
	title := `AC/DC & "Friends" <live>`
	uri := "http://10.0.0.2:6060/stream/a.flac?x=1&y=2"
	m := Metadata{Title: title, Artist: title, Album: title, ArtURL: uri, Mime: "audio/flac", Duration: 3725}
	if err := d.SetURI(context.Background(), uri, m); err != nil {
		t.Fatal(err)
	}
	s := fake.Get()
	var didl struct {
		Item struct {
			Title   string `xml:"title"`
			Creator string `xml:"creator"`
			Album   string `xml:"album"`
			Art     string `xml:"albumArtURI"`
			Res     struct {
				Info     string `xml:"protocolInfo,attr"`
				Duration string `xml:"duration,attr"`
				URL      string `xml:",chardata"`
			} `xml:"res"`
		} `xml:"item"`
	}
	if err := xml.Unmarshal([]byte(s.Metadata), &didl); err != nil {
		t.Fatalf("metadata is not XML: %v\n%s", err, s.Metadata)
	}
	i := didl.Item
	if s.URI != uri || i.Title != title || i.Creator != title || i.Album != title || i.Art != uri ||
		i.Res.URL != uri || i.Res.Info != "http-get:*:audio/flac:*" || i.Res.Duration != "1:02:05" {
		t.Fatalf("got URI %q and %+v", s.URI, i)
	}
}

func TestChooseDenon(t *testing.T) {
	describe := func(manufacturer string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `<root xmlns="urn:schemas-upnp-org:device-1-0"><device>
<deviceType>urn:schemas-upnp-org:device:MediaRenderer:1</deviceType><friendlyName>`+manufacturer+`</friendlyName>
<manufacturer>`+manufacturer+`</manufacturer><serviceList>
<service><serviceType>urn:schemas-upnp-org:service:AVTransport:1</serviceType><controlURL>/av</controlURL></service>
<service><serviceType>urn:schemas-upnp-org:service:RenderingControl:1</serviceType><controlURL>/rc</controlURL></service>
</serviceList></device></root>`)
		}))
		t.Cleanup(srv.Close)
		return srv.URL + "/d.xml"
	}
	answer := func(location, server string) *http.Response {
		return &http.Response{Header: http.Header{"Location": {location}, "Server": {server}}}
	}
	other, byName, byServer := describe("Other"), describe("Denon"), describe("Unnamed")

	if _, err := choose(context.Background(), []*http.Response{answer(other, "Linux")}); err == nil {
		t.Fatal("chose a renderer that is not a Denon")
	}
	want := min(byName, byServer)
	for _, order := range [][2]string{{byName, byServer}, {byServer, byName}} {
		responses := []*http.Response{answer(other, "Linux")}
		for _, loc := range order {
			server := "Linux"
			if loc == byServer {
				server = "Linux UPnP/1.0 Denon-Heos/1"
			}
			responses = append(responses, answer(loc, server))
		}
		d, err := choose(context.Background(), responses)
		if err != nil || "http://"+d.Address+"/d.xml" != want {
			t.Fatalf("got %+v err %v, want %s", d, err, want)
		}
	}
}

func TestSeconds(t *testing.T) {
	for in, want := range map[string]int{"0:03:25": 205, "01:00:00.500": 3600, "NOT_IMPLEMENTED": 0, "": 0} {
		if got := seconds(in); got != want {
			t.Errorf("seconds(%q) = %d, want %d", in, got, want)
		}
	}
}
