// Package config reads BeClip's settings from environment variables and
// validates them.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config holds every validated setting.
type Config struct {
	// Origin is the normalized external origin from BECLIP_PUBLIC_URL:
	// lowercase scheme and host, no default port, no path.
	Origin string
	// RPID is the WebAuthn relying party ID: the host name of Origin.
	RPID            string
	Listen          string
	DataDir         string
	KeyFile         string
	TrustedProxies  []netip.Prefix
	RetentionItems  int
	RetentionDays   int
	SensitiveTTL    time.Duration
	MaxTextBytes    int64
	MaxFileBytes    int64
	BackupRecipient string
}

// Load reads the settings through getenv (os.Getenv in production).
// The returned error names the variable at fault.
func Load(getenv func(string) string) (Config, error) {
	var c Config
	var errs []error
	fail := func(name string, err error) {
		errs = append(errs, fmt.Errorf("%s: %w", name, err))
	}
	get := func(name, def string) string {
		if v := getenv(name); v != "" {
			return v
		}
		return def
	}

	if origin, rpid, err := parsePublicURL(getenv("BECLIP_PUBLIC_URL")); err != nil {
		fail("BECLIP_PUBLIC_URL", err)
	} else {
		c.Origin, c.RPID = origin, rpid
	}

	c.Listen = get("BECLIP_LISTEN", ":8080")
	if err := checkListen(c.Listen); err != nil {
		fail("BECLIP_LISTEN", err)
	}

	var err error
	if c.DataDir, err = absPath(get("BECLIP_DATA_DIR", "/data")); err != nil {
		fail("BECLIP_DATA_DIR", err)
	}
	if c.KeyFile, err = absPath(get("BECLIP_KEY_FILE", "/run/secrets/beclip_key")); err != nil {
		fail("BECLIP_KEY_FILE", err)
	}
	if c.DataDir != "" && c.KeyFile != "" && within(c.KeyFile, c.DataDir) {
		fail("BECLIP_KEY_FILE", errors.New("must not be inside BECLIP_DATA_DIR"))
	}

	if c.TrustedProxies, err = parsePrefixes(getenv("BECLIP_TRUSTED_PROXIES")); err != nil {
		fail("BECLIP_TRUSTED_PROXIES", err)
	}
	if c.RetentionItems, err = positiveInt(get("BECLIP_RETENTION_ITEMS", "500")); err != nil {
		fail("BECLIP_RETENTION_ITEMS", err)
	}
	if c.RetentionDays, err = positiveInt(get("BECLIP_RETENTION_DAYS", "30")); err != nil {
		fail("BECLIP_RETENTION_DAYS", err)
	}
	if c.SensitiveTTL, err = positiveDuration(get("BECLIP_SENSITIVE_TTL", "15m")); err != nil {
		fail("BECLIP_SENSITIVE_TTL", err)
	}
	if n, err := positiveInt(get("BECLIP_MAX_TEXT_BYTES", "1048576")); err != nil {
		fail("BECLIP_MAX_TEXT_BYTES", err)
	} else {
		c.MaxTextBytes = int64(n)
	}
	if n, err := positiveInt(get("BECLIP_MAX_FILE_BYTES", "20971520")); err != nil {
		fail("BECLIP_MAX_FILE_BYTES", err)
	} else if n > maxFileBytes {
		fail("BECLIP_MAX_FILE_BYTES", fmt.Errorf("must be at most %d", maxFileBytes))
	} else {
		c.MaxFileBytes = int64(n)
	}
	c.BackupRecipient = getenv("BECLIP_BACKUP_RECIPIENT")

	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return c, nil
}

// maxFileBytes caps BECLIP_MAX_FILE_BYTES well below SQLite's limit of
// 1,000,000,000 bytes per value (a sealed file is a few bytes larger).
const maxFileBytes = 256 << 20

// parsePublicURL returns the origin and the WebAuthn RP ID of s.
// Passkeys need a domain name as host, so IP literals are rejected; http
// is allowed only for localhost, which browsers treat as secure.
func parsePublicURL(s string) (origin, rpid string, err error) {
	if s == "" {
		return "", "", errors.New("required")
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", "", err
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "":
		return "", "", errors.New("missing host")
	case u.User != nil:
		return "", "", errors.New("must not contain user info")
	case u.Path != "" && u.Path != "/":
		return "", "", errors.New("must not contain a path")
	case u.RawQuery != "" || u.ForceQuery:
		return "", "", errors.New("must not contain a query")
	case u.Fragment != "":
		return "", "", errors.New("must not contain a fragment")
	case scheme != "https" && scheme != "http":
		return "", "", fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	if _, err := netip.ParseAddr(host); err == nil || endsInNumber(host) {
		return "", "", errors.New("host must be a domain name, not an IP address (passkeys require one)")
	}
	for _, r := range host {
		if r > 127 {
			return "", "", errors.New("host must be ASCII; use the punycode form (xn--...)")
		}
	}
	if scheme == "http" && host != "localhost" {
		return "", "", errors.New("http is allowed only for localhost")
	}
	hostport := host
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return "", "", fmt.Errorf("invalid port %q", p)
		}
		if !(scheme == "https" && n == 443) && !(scheme == "http" && n == 80) {
			hostport += ":" + strconv.FormatUint(n, 10)
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return "", "", errors.New("empty port")
	}
	return scheme + "://" + hostport, host, nil
}

// endsInNumber reports whether the last label of host is all digits or
// starts with "0x"; browsers parse such a host as an IPv4 address or
// reject it (the URL standard's "ends in a number" rule).
func endsInNumber(host string) bool {
	host = strings.TrimSuffix(host, ".")
	last := host[strings.LastIndexByte(host, '.')+1:]
	if strings.HasPrefix(last, "0x") {
		return true
	}
	if last == "" {
		return false
	}
	for _, r := range last {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// checkListen accepts host:port with a numeric port from 0 to 65535 (0
// picks a free port).
func checkListen(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("invalid port %q", port)
	}
	return nil
}

func parsePrefixes(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for part := range strings.SplitSeq(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		p, err := netip.ParsePrefix(part)
		if err != nil {
			return nil, err
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

func positiveInt(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, err
	}
	if n <= 0 {
		return 0, errors.New("must be positive")
	}
	return n, nil
}

func positiveDuration(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, errors.New("must be positive")
	}
	return d, nil
}

// VerifyPaths repeats the "key file outside the data directory" check on
// the real paths, with symbolic links resolved. A path that doesn't exist
// yet is compared as given.
func (c Config) VerifyPaths() error {
	if within(resolve(c.KeyFile), resolve(c.DataDir)) {
		return errors.New("BECLIP_KEY_FILE: must not be inside BECLIP_DATA_DIR (after resolving symbolic links)")
	}
	return nil
}

func resolve(path string) string {
	if r, err := filepath.EvalSymlinks(path); err == nil {
		return r
	}
	return path
}

func absPath(s string) (string, error) {
	return filepath.Abs(s)
}

// within reports whether path is dir or lies below it (lexically).
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
