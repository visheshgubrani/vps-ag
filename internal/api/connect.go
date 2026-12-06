package api

import (
	"encoding/hex"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// DefaultPort is the daemon API port.
const DefaultPort = 7443

// Connection is a parsed connection string:
// kajo://<token>@<host>:<port>#sha256:<hex SPKI pin>.
type Connection struct {
	Token string
	Host  string
	Port  int
	// Pin is the lowercase hex SHA-256 of the daemon cert's public key (SPKI).
	Pin string
}

// String encodes c as a connection string. It contains the token.
func (c Connection) String() string {
	u := url.URL{
		Scheme:   "kajo",
		User:     url.User(c.Token),
		Host:     net.JoinHostPort(c.Host, strconv.Itoa(c.Port)),
		Fragment: "sha256:" + c.Pin,
	}
	return u.String()
}

// Address returns host:port.
func (c Connection) Address() string { return net.JoinHostPort(c.Host, strconv.Itoa(c.Port)) }

// ParseConnection parses a connection string. Errors are connect_invalid and
// never echo the token.
func ParseConnection(s string) (Connection, error) {
	s = strings.TrimSpace(s)
	bad := func(why string) error {
		return Errorf(CodeConnectInvalid, "invalid connection string %q: %s", MaskConnection(s), why).
			WithHint("expected kajo://<token>@<host>:<port>#sha256:<fingerprint>, as printed by `kajo server install`")
	}
	u, err := url.Parse(s)
	if err != nil {
		return Connection{}, bad("not a URL")
	}
	if u.Scheme != "kajo" {
		return Connection{}, bad("scheme must be kajo://")
	}
	if u.User == nil || u.User.Username() == "" {
		return Connection{}, bad("missing token")
	}
	if _, hasPass := u.User.Password(); hasPass {
		return Connection{}, bad("token must not contain ':'")
	}
	host := u.Hostname()
	if host == "" {
		return Connection{}, bad("missing host")
	}
	port := DefaultPort
	if p := u.Port(); p != "" {
		port, err = strconv.Atoi(p)
		if err != nil || port < 1 || port > 65535 {
			return Connection{}, bad("invalid port")
		}
	}
	if u.Path != "" || u.RawQuery != "" {
		return Connection{}, bad("unexpected path or query")
	}
	pin, ok := strings.CutPrefix(u.Fragment, "sha256:")
	if !ok {
		return Connection{}, bad("missing #sha256:<fingerprint>")
	}
	pin = strings.ToLower(pin)
	if b, err := hex.DecodeString(pin); err != nil || len(b) != 32 {
		return Connection{}, bad("fingerprint must be 64 hex characters")
	}
	return Connection{Token: u.User.Username(), Host: host, Port: port, Pin: pin}, nil
}

// MaskConnection hides anything that could be a token in s. When s has no
// recognisable structure, nothing of it is shown.
func MaskConnection(s string) string {
	rest, ok := strings.CutPrefix(s, "kajo://")
	if !ok {
		return "[redacted]"
	}
	at := strings.LastIndex(rest, "@")
	if at < 0 {
		return "kajo://[redacted]"
	}
	return "kajo://[redacted]@" + rest[at+1:]
}
