// Package config reads the environment.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

const defaultCEOLPort = "60006"

type Config struct {
	IngressListen string // optional Supervisor-only listener, disabled by default
	PlexURL       string
	PlexToken     string
	CEOLHost      string // host:port, empty means SSDP discovery
	PublicURL     string // empty means derived from the route to the CEOL
	Listen        string
	DBPath        string
}

// Load reports every invalid variable at once. No message contains a value of PLEX_TOKEN.
func Load(getenv func(string) string) (Config, error) {
	var c Config
	var errs []error
	var err error
	fail := func(name string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}

	c.PlexURL, err = baseURL(getenv("PLEX_URL"))
	if err == nil && c.PlexURL == "" {
		err = errors.New("is required, for example http://192.168.1.10:32400")
	}
	fail("PLEX_URL", err)

	c.PlexToken = strings.TrimSpace(getenv("PLEX_TOKEN"))
	switch {
	case c.PlexToken == "":
		fail("PLEX_TOKEN", errors.New("is required"))
	case strings.ContainsFunc(c.PlexToken, func(r rune) bool { return r <= ' ' || r > '~' }):
		fail("PLEX_TOKEN", errors.New("contains spaces or unprintable characters"))
	}

	c.DBPath = getenv("DB_PATH")
	if c.DBPath == "" {
		c.DBPath = "plex2ceol.db"
	}

	c.CEOLHost, err = hostPort(strings.TrimSpace(getenv("CEOL_HOST")))
	fail("CEOL_HOST", err)
	c.PublicURL, err = baseURL(getenv("PUBLIC_URL"))
	fail("PUBLIC_URL", err)
	c.IngressListen = getenv("INGRESS_LISTEN")
	if c.IngressListen != "" {
		if _, err := Listen(func(string) string { return c.IngressListen }); err != nil {
			fail("INGRESS_LISTEN", err)
		}
	}
	c.Listen, err = Listen(getenv)
	if err != nil {
		errs = append(errs, err)
	}
	return c, errors.Join(errs...)
}

// Listen is separate so the health check needs no other variable.
func Listen(getenv func(string) string) (string, error) {
	s := getenv("LISTEN")
	if s == "" {
		return ":6060", nil
	}
	_, port, err := net.SplitHostPort(s)
	if err != nil || !validPort(port) {
		return "", fmt.Errorf("LISTEN: %q is not an address like :6060", s)
	}
	return s, nil
}

func baseURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	// The value is not echoed: someone may have pasted a URL with a token in it.
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("must be an http or https URL without user, query or fragment")
	}
	return strings.TrimRight(s, "/"), nil
}

func hostPort(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		host, port = strings.Trim(s, "[]"), defaultCEOLPort
	}
	badName := strings.ContainsFunc(host, func(r rune) bool {
		return !(r == '.' || r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	})
	if host == "" || !validPort(port) || net.ParseIP(host) == nil && badName {
		return "", fmt.Errorf("%q is not a host name or IP with an optional :port", s)
	}
	return net.JoinHostPort(host, port), nil
}

func validPort(s string) bool {
	n, err := strconv.ParseUint(s, 10, 16)
	return err == nil && n > 0
}
