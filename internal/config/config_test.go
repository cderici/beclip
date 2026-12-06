package config

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func base() map[string]string {
	return map[string]string{"BECLIP_PUBLIC_URL": "https://clip.example.com"}
}

func TestDefaults(t *testing.T) {
	c, err := Load(env(base()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Origin != "https://clip.example.com" || c.RPID != "clip.example.com" {
		t.Errorf("Origin %q, RPID %q", c.Origin, c.RPID)
	}
	checks := []struct {
		name      string
		got, want any
	}{
		{"Listen", c.Listen, ":8080"},
		{"DataDir", c.DataDir, "/data"},
		{"KeyFile", c.KeyFile, "/run/secrets/beclip_key"},
		{"TrustedProxies", len(c.TrustedProxies), 0},
		{"RetentionItems", c.RetentionItems, 500},
		{"RetentionDays", c.RetentionDays, 30},
		{"SensitiveTTL", c.SensitiveTTL, 15 * time.Minute},
		{"MaxTextBytes", c.MaxTextBytes, int64(1 << 20)},
		{"MaxFileBytes", c.MaxFileBytes, int64(20 << 20)},
		{"BackupRecipient", c.BackupRecipient, ""},
	}
	for _, ch := range checks {
		if ch.got != ch.want {
			t.Errorf("%s = %v, want %v", ch.name, ch.got, ch.want)
		}
	}
}

func TestExplicitValues(t *testing.T) {
	m := base()
	m["BECLIP_LISTEN"] = "127.0.0.1:9000"
	m["BECLIP_DATA_DIR"] = "/srv/beclip/data"
	m["BECLIP_KEY_FILE"] = "/srv/beclip/key"
	m["BECLIP_TRUSTED_PROXIES"] = "192.168.1.204/32, 10.1.2.3/8,fd00::1/64"
	m["BECLIP_RETENTION_ITEMS"] = "10"
	m["BECLIP_RETENTION_DAYS"] = "2"
	m["BECLIP_SENSITIVE_TTL"] = "90s"
	m["BECLIP_MAX_TEXT_BYTES"] = "4096"
	m["BECLIP_MAX_FILE_BYTES"] = "268435456"
	m["BECLIP_BACKUP_RECIPIENT"] = "age1example"
	c, err := Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	wantPrefixes := []netip.Prefix{
		netip.MustParsePrefix("192.168.1.204/32"),
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("fd00::/64"),
	}
	if len(c.TrustedProxies) != len(wantPrefixes) {
		t.Fatalf("TrustedProxies = %v", c.TrustedProxies)
	}
	for i, p := range wantPrefixes {
		if c.TrustedProxies[i] != p {
			t.Errorf("TrustedProxies[%d] = %v, want %v", i, c.TrustedProxies[i], p)
		}
	}
	checks := []struct {
		name      string
		got, want any
	}{
		{"Listen", c.Listen, "127.0.0.1:9000"},
		{"DataDir", c.DataDir, "/srv/beclip/data"},
		{"KeyFile", c.KeyFile, "/srv/beclip/key"},
		{"RetentionItems", c.RetentionItems, 10},
		{"RetentionDays", c.RetentionDays, 2},
		{"SensitiveTTL", c.SensitiveTTL, 90 * time.Second},
		{"MaxTextBytes", c.MaxTextBytes, int64(4096)},
		{"MaxFileBytes", c.MaxFileBytes, int64(256 << 20)},
		{"BackupRecipient", c.BackupRecipient, "age1example"},
	}
	for _, ch := range checks {
		if ch.got != ch.want {
			t.Errorf("%s = %v, want %v", ch.name, ch.got, ch.want)
		}
	}
}

func TestPublicURLNormalization(t *testing.T) {
	cases := map[string]struct{ origin, rpid string }{
		"https://clip.example.com":       {"https://clip.example.com", "clip.example.com"},
		"https://clip.example.com/":      {"https://clip.example.com", "clip.example.com"},
		"HTTPS://Clip.Example.COM":       {"https://clip.example.com", "clip.example.com"},
		"https://clip.example.com:443":   {"https://clip.example.com", "clip.example.com"},
		"https://clip.example.com:0443":  {"https://clip.example.com", "clip.example.com"},
		"https://clip.example.com:8443/": {"https://clip.example.com:8443", "clip.example.com"},
		"https://xn--bcher-kva.example":  {"https://xn--bcher-kva.example", "xn--bcher-kva.example"},
		"http://localhost:8080":          {"http://localhost:8080", "localhost"},
		"http://localhost:80":            {"http://localhost", "localhost"},
		"http://LOCALHOST":               {"http://localhost", "localhost"},
		"https://a1.example.com":         {"https://a1.example.com", "a1.example.com"},
		"https://123.example":            {"https://123.example", "123.example"},
	}
	for in, want := range cases {
		m := base()
		m["BECLIP_PUBLIC_URL"] = in
		c, err := Load(env(m))
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if c.Origin != want.origin || c.RPID != want.rpid {
			t.Errorf("%q: origin %q rpid %q, want %q %q", in, c.Origin, c.RPID, want.origin, want.rpid)
		}
	}
}

func TestInvalidValues(t *testing.T) {
	cases := []struct{ name, value, wantErr string }{
		{"BECLIP_PUBLIC_URL", "", "BECLIP_PUBLIC_URL: required"},
		{"BECLIP_PUBLIC_URL", "https://clip.example.com/app", "BECLIP_PUBLIC_URL: must not contain a path"},
		{"BECLIP_PUBLIC_URL", "https://clip.example.com/?a=b", "BECLIP_PUBLIC_URL: must not contain a query"},
		{"BECLIP_PUBLIC_URL", "https://clip.example.com/#x", "BECLIP_PUBLIC_URL: must not contain a fragment"},
		{"BECLIP_PUBLIC_URL", "https://u:p@clip.example.com", "BECLIP_PUBLIC_URL: must not contain user info"},
		{"BECLIP_PUBLIC_URL", "http://clip.example.com", "BECLIP_PUBLIC_URL: http is allowed only for localhost"},
		{"BECLIP_PUBLIC_URL", "ftp://clip.example.com", `BECLIP_PUBLIC_URL: unsupported scheme "ftp"`},
		{"BECLIP_PUBLIC_URL", "clip.example.com", "BECLIP_PUBLIC_URL: missing host"},
		{"BECLIP_PUBLIC_URL", "http://127.0.0.1:8080", "BECLIP_PUBLIC_URL: host must be a domain name, not an IP address (passkeys require one)"},
		{"BECLIP_PUBLIC_URL", "https://[::1]", "BECLIP_PUBLIC_URL: host must be a domain name, not an IP address (passkeys require one)"},
		{"BECLIP_PUBLIC_URL", "https://127.1", "BECLIP_PUBLIC_URL: host must be a domain name, not an IP address (passkeys require one)"},
		{"BECLIP_PUBLIC_URL", "https://0x7f.0.0.1", "BECLIP_PUBLIC_URL: host must be a domain name, not an IP address (passkeys require one)"},
		{"BECLIP_PUBLIC_URL", "https://foo.123", "BECLIP_PUBLIC_URL: host must be a domain name, not an IP address (passkeys require one)"},
		{"BECLIP_PUBLIC_URL", "https://bücher.example", "BECLIP_PUBLIC_URL: host must be ASCII; use the punycode form (xn--...)"},
		{"BECLIP_PUBLIC_URL", "https://clip.example.com:99999", `BECLIP_PUBLIC_URL: invalid port "99999"`},
		{"BECLIP_PUBLIC_URL", "https://clip.example.com:0", `BECLIP_PUBLIC_URL: invalid port "0"`},
		{"BECLIP_PUBLIC_URL", "https://clip.example.com:", "BECLIP_PUBLIC_URL: empty port"},
		{"BECLIP_LISTEN", "8080", "BECLIP_LISTEN: address 8080: missing port in address"},
		{"BECLIP_LISTEN", ":99999", `BECLIP_LISTEN: invalid port "99999"`},
		{"BECLIP_LISTEN", ":abc", `BECLIP_LISTEN: invalid port "abc"`},
		{"BECLIP_LISTEN", "127.0.0.1:", `BECLIP_LISTEN: invalid port ""`},
		{"BECLIP_TRUSTED_PROXIES", "192.168.1.204", `BECLIP_TRUSTED_PROXIES: netip.ParsePrefix("192.168.1.204"): no '/'`},
		{"BECLIP_RETENTION_ITEMS", "0", "BECLIP_RETENTION_ITEMS: must be positive"},
		{"BECLIP_RETENTION_ITEMS", "ten", `BECLIP_RETENTION_ITEMS: strconv.Atoi: parsing "ten": invalid syntax`},
		{"BECLIP_RETENTION_DAYS", "-1", "BECLIP_RETENTION_DAYS: must be positive"},
		{"BECLIP_SENSITIVE_TTL", "0s", "BECLIP_SENSITIVE_TTL: must be positive"},
		{"BECLIP_SENSITIVE_TTL", "15", `BECLIP_SENSITIVE_TTL: time: missing unit in duration "15"`},
		{"BECLIP_MAX_TEXT_BYTES", "0", "BECLIP_MAX_TEXT_BYTES: must be positive"},
		{"BECLIP_MAX_FILE_BYTES", "0", "BECLIP_MAX_FILE_BYTES: must be positive"},
		{"BECLIP_MAX_FILE_BYTES", "268435457", "BECLIP_MAX_FILE_BYTES: must be at most 268435456"},
		{"BECLIP_MAX_FILE_BYTES", "20M", `BECLIP_MAX_FILE_BYTES: strconv.Atoi: parsing "20M": invalid syntax`},
	}
	for _, tc := range cases {
		m := base()
		m[tc.name] = tc.value
		_, err := Load(env(m))
		if err == nil || err.Error() != tc.wantErr {
			t.Errorf("%s=%q: error %v, want %q", tc.name, tc.value, err, tc.wantErr)
		}
	}
}

func TestKeyFileInsideDataDir(t *testing.T) {
	for _, key := range []string{"/data/key", "/data/sub/key", "/data", "/data/../data/key"} {
		m := base()
		m["BECLIP_DATA_DIR"] = "/data"
		m["BECLIP_KEY_FILE"] = key
		_, err := Load(env(m))
		want := "BECLIP_KEY_FILE: must not be inside BECLIP_DATA_DIR"
		if err == nil || err.Error() != want {
			t.Errorf("key %q: error %v, want %q", key, err, want)
		}
	}
	for _, key := range []string{"/data2/key", "/run/secrets/key", "/"} {
		m := base()
		m["BECLIP_DATA_DIR"] = "/data"
		m["BECLIP_KEY_FILE"] = key
		if _, err := Load(env(m)); err != nil {
			t.Errorf("key %q: unexpected error %v", key, err)
		}
	}
}

func TestRelativePathsBecomeAbsolute(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	m := base()
	m["BECLIP_DATA_DIR"] = "data"
	m["BECLIP_KEY_FILE"] = "secrets/key"
	c, err := Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if c.DataDir != filepath.Join(wd, "data") || c.KeyFile != filepath.Join(wd, "secrets/key") {
		t.Fatalf("DataDir %q, KeyFile %q", c.DataDir, c.KeyFile)
	}
	m["BECLIP_KEY_FILE"] = "data/key"
	if _, err := Load(env(m)); err == nil || err.Error() != "BECLIP_KEY_FILE: must not be inside BECLIP_DATA_DIR" {
		t.Fatalf("relative key inside relative data dir: %v", err)
	}
}

func TestVerifyPathsResolvesSymlinks(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "key"), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := base()
	m["BECLIP_DATA_DIR"] = link
	m["BECLIP_KEY_FILE"] = filepath.Join(real, "key")
	c, err := Load(env(m))
	if err != nil {
		t.Fatalf("lexical check should pass: %v", err)
	}
	want := "BECLIP_KEY_FILE: must not be inside BECLIP_DATA_DIR (after resolving symbolic links)"
	if err := c.VerifyPaths(); err == nil || err.Error() != want {
		t.Fatalf("VerifyPaths = %v, want %q", err, want)
	}

	m["BECLIP_DATA_DIR"] = filepath.Join(dir, "not-yet")
	c, err = Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.VerifyPaths(); err != nil {
		t.Fatalf("separate paths: %v", err)
	}
}

func TestSeveralErrorsAreAllReported(t *testing.T) {
	m := map[string]string{"BECLIP_RETENTION_DAYS": "0"}
	_, err := Load(env(m))
	if err == nil {
		t.Fatal("want error")
	}
	for _, want := range []string{"BECLIP_PUBLIC_URL: required", "BECLIP_RETENTION_DAYS: must be positive"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}
