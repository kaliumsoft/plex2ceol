package config

import (
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	base := map[string]string{"PLEX_URL": "http://plex:32400/", "PLEX_TOKEN": "s3cret"}
	tests := []struct {
		name, key, value string
		wantErr          string
		check            func(Config) bool
	}{
		{name: "defaults", check: func(c Config) bool {
			return c.PlexURL == "http://plex:32400" && c.CEOLHost == "" && c.PublicURL == "" && c.Listen == ":6060" && c.DBPath == "plex2ceol.db"
		}},
		{name: "ip", key: "CEOL_HOST", value: "10.0.0.5", check: func(c Config) bool { return c.CEOLHost == "10.0.0.5:60006" }},
		{name: "host and port", key: "CEOL_HOST", value: "ceol.lan:1234", check: func(c Config) bool { return c.CEOLHost == "ceol.lan:1234" }},
		{name: "ipv6", key: "CEOL_HOST", value: "fe80::1", check: func(c Config) bool { return c.CEOLHost == "[fe80::1]:60006" }},
		{name: "public", key: "PUBLIC_URL", value: "http://10.0.0.2:6060/", check: func(c Config) bool { return c.PublicURL == "http://10.0.0.2:6060" }},
		{name: "db path", key: "DB_PATH", value: "/data/x.db", check: func(c Config) bool { return c.DBPath == "/data/x.db" }},
		{name: "no url", key: "PLEX_URL", value: "", wantErr: "PLEX_URL"},
		{name: "no scheme", key: "PLEX_URL", value: "plex:32400", wantErr: "PLEX_URL"},
		{name: "token in url", key: "PLEX_URL", value: "http://plex?X-Plex-Token=s3cret", wantErr: "PLEX_URL"},
		{name: "no token", key: "PLEX_TOKEN", value: "", wantErr: "PLEX_TOKEN"},
		{name: "bad token", key: "PLEX_TOKEN", value: "s3cret\nx", wantErr: "PLEX_TOKEN"},
		{name: "url as host", key: "CEOL_HOST", value: "http://10.0.0.5", wantErr: "CEOL_HOST"},
		{name: "bad port", key: "CEOL_HOST", value: "ceol:99999", wantErr: "CEOL_HOST"},
		{name: "bad public", key: "PUBLIC_URL", value: "10.0.0.2", wantErr: "PUBLIC_URL"},
		{name: "ingress", key: "INGRESS_LISTEN", value: ":8099", check: func(c Config) bool { return c.IngressListen == ":8099" }},
		{name: "bad ingress", key: "INGRESS_LISTEN", value: "broken", wantErr: "INGRESS_LISTEN"},
		{name: "bad listen", key: "LISTEN", value: "6060", wantErr: "LISTEN"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := Load(func(k string) string {
				if k == tt.key {
					return tt.value
				}
				return base[k]
			})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want one naming %s", err, tt.wantErr)
				}
				if strings.Contains(err.Error(), "s3cret") {
					t.Fatalf("error leaks the token: %v", err)
				}
				return
			}
			if err != nil || !tt.check(c) {
				t.Fatalf("err %v, config %+v", err, c)
			}
		})
	}
}
