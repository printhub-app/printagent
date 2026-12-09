package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLoadKeepsDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(path, []byte(`{"targets": ["192.168.10.0/24", "copieur.exemple.local"], "readInterval": "30m"}`), 0o600)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Targets) != 2 || time.Duration(c.ReadInterval) != 30*time.Minute {
		t.Errorf("settings from the file: %+v", c)
	}
	if time.Duration(c.DiscoverInterval) != 4*time.Hour || c.ArchiveDays != 30 || c.SNMP.Version != "2c" || c.Discovery.MaxHosts != 1024 {
		t.Errorf("settings left out should keep their defaults: %+v", c)
	}
	if err := c.Validate(); err != nil {
		t.Error(err)
	}

	os.WriteFile(path, []byte(`{"readIntervall": "1h"}`), 0o600)
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "readIntervall") {
		t.Errorf("an unknown setting should be refused and named: %v", err)
	}
	os.WriteFile(path, []byte(`{"readInterval": 3600}`), 0o600)
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "guillemets") {
		t.Errorf("a duration without quotes should be explained: %v", err)
	}
}

func TestSaveAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	c := Default()
	c.Targets = []string{"192.168.10.0/24"}
	c.ReadInterval = Duration(90 * time.Minute)
	if err := Save(path, c); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	for _, want := range []string{`"readInterval": "1h30m"`, `"discoverInterval": "4h"`, `"timeout": "3s"`, `"exclude": []`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("the file should hold %s:\n%s", want, data)
		}
	}
	if strings.Contains(string(data), "v3") {
		t.Errorf("SNMPv3 settings should stay out of a v2c file:\n%s", data)
	}
	back, err := Load(path)
	if err != nil || back.ReadInterval != c.ReadInterval || back.Targets[0] != c.Targets[0] {
		t.Errorf("round trip: %+v %v", back, err)
	}
	if info, _ := os.Stat(path); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("the file holds the community and should be private, mode %v", info.Mode().Perm())
	}
}

func TestValidate(t *testing.T) {
	cases := []struct {
		change func(*Config)
		field  string // empty: valid
	}{
		{func(c *Config) {}, ""},
		{func(c *Config) { c.SNMP.Version = "4" }, "snmp.version"},
		{func(c *Config) { c.SNMP.Version = "3" }, "snmp.v3User"},
		{func(c *Config) { c.SNMP.Version, c.SNMP.V3User, c.SNMP.V3Auth = "3", "agent", "SHA3" }, "snmp.v3Auth"},
		{func(c *Config) { c.SNMP.Version, c.SNMP.V3User, c.SNMP.V3Level = "3", "agent", "authNoPriv" }, ""},
		{func(c *Config) { c.SNMP.Timeout = Duration(10 * time.Millisecond) }, "snmp.timeout"},
		{func(c *Config) { c.Targets = []string{"10.0.0.300"} }, "targets"},
		{func(c *Config) { c.Targets = []string{"10.0.0.0/16"} }, "targets"},
		{func(c *Config) { c.Exclude = []string{"copieur.exemple.local"} }, "exclude"},
		{func(c *Config) { c.Server = "http://192.0.2.10:8787" }, "server"},
		{func(c *Config) { c.Server, c.AllowHTTP = "http://192.0.2.10:8787", true }, ""},
		{func(c *Config) { c.Proxy = "http://agent:secret@proxy.exemple.fr:3128" }, "proxy"},
		{func(c *Config) { c.ReadInterval = Duration(30 * time.Second) }, "readInterval"},
		{func(c *Config) { c.DiscoverInterval = Duration(30 * time.Minute) }, "discoverInterval"},
		{func(c *Config) { c.ArchiveDays = 0 }, "archiveDays"},
		{func(c *Config) { c.ArchiveDays, c.Server = 0, "https://printhub.exemple.fr" }, ""},
	}
	for i, tc := range cases {
		c := Default()
		tc.change(&c)
		err := c.Validate()
		switch {
		case tc.field == "" && err != nil:
			t.Errorf("case %d should be valid: %v", i, err)
		case tc.field != "" && (err == nil || !strings.HasPrefix(err.Error(), tc.field+" :")):
			t.Errorf("case %d should be refused on %s: %v", i, tc.field, err)
		}
	}
}

func TestFormatDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		time.Hour: "1h", 4 * time.Hour: "4h", 90 * time.Minute: "1h30m", time.Minute: "1m",
		3 * time.Second: "3s", 500 * time.Millisecond: "500ms", 90 * time.Second: "1m30s",
	} {
		if got := FormatDuration(d); got != want {
			t.Errorf("FormatDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestSecrets(t *testing.T) {
	dir := t.TempDir()
	if v, err := ReadSecret(dir, TokenFile); v != "" || err != nil {
		t.Errorf("a missing secret is empty: %q %v", v, err)
	}
	if err := WriteSecret(dir, TokenFile, "pha_test_token"); err != nil {
		t.Fatal(err)
	}
	if v, _ := ReadSecret(dir, TokenFile); v != "pha_test_token" {
		t.Errorf("token = %q", v)
	}
	if info, _ := os.Stat(filepath.Join(dir, TokenFile)); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("a secret should be private, mode %v", info.Mode().Perm())
	}
	WriteSecret(dir, TokenFile, "")
	if _, err := os.Stat(filepath.Join(dir, TokenFile)); !os.IsNotExist(err) {
		t.Error("an empty secret should remove the file")
	}
}

func TestDefaultPaths(t *testing.T) {
	env := map[string]string{"ProgramData": `D:\Donnees`, "ProgramFiles": `D:\Programmes\`}
	w := defaultPaths("windows", func(k string) string { return env[k] })
	if w.Config != `D:\Donnees\printagent\config.json` || w.Data != `D:\Donnees\printagent` || w.Bin != `D:\Programmes\printagent\printagent.exe` {
		t.Errorf("windows = %+v", w)
	}
	if w := defaultPaths("windows", func(string) string { return "" }); w.Data != `C:\ProgramData\printagent` {
		t.Errorf("windows without environment = %+v", w)
	}
	if l := defaultPaths("linux", nil); l.Config != "/etc/printagent/config.json" || l.Data != "/var/lib/printagent" {
		t.Errorf("linux = %+v", l)
	}
	m := defaultPaths("darwin", nil)
	if m.Config != "/Library/Application Support/printagent/config.json" || m.Data != "/Library/Application Support/printagent" ||
		m.Bin != "/usr/local/bin/printagent" {
		t.Errorf("darwin = %+v", m)
	}
}

func TestSecureDirTakesOnlyItsOwnFolders(t *testing.T) {
	base := t.TempDir()
	if err := SecureDir(base); err == nil {
		t.Error("an existing folder not named after printagent should be refused")
	}
	own := filepath.Join(base, "printagent")
	if err := SecureDir(own); err != nil {
		t.Fatalf("a new folder should be created: %v", err)
	}
	if err := SecureDir(own); err != nil {
		t.Errorf("the folder of the agent should be taken again: %v", err)
	}
	if err := SecureDir(filepath.Join(base, "data")); err != nil {
		t.Errorf("a new folder of any name should be created: %v", err)
	}
}
