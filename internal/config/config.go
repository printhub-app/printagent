// Package config holds the settings of the agent when it runs unattended, as a service: a JSON
// file, with the secrets (token, passwords) in separate files next to it, never on a command line.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/printhub-app/printagent/internal/discovery"
	"github.com/printhub-app/printagent/internal/upload"
)

type Config struct {
	// Targets are IPv4 addresses, CIDR ranges and host names. Empty: the local networks of the
	// machine.
	Targets   []string  `json:"targets"`
	Exclude   []string  `json:"exclude"`
	SNMP      SNMP      `json:"snmp"`
	Discovery Discovery `json:"discovery"`
	// Server is the platform. Empty: readings are only archived on the machine.
	Server           string   `json:"server,omitempty"`
	Proxy            string   `json:"proxy,omitempty"`
	AllowHTTP        bool     `json:"allowHTTP,omitempty"`
	ReadInterval     Duration `json:"readInterval"`
	DiscoverInterval Duration `json:"discoverInterval"`
	// ArchiveDays is how long each round stays in <data>/readings. 0: no archive.
	ArchiveDays int `json:"archiveDays"`
}

type SNMP struct {
	Version   string   `json:"version"`
	Community string   `json:"community,omitempty"`
	Port      int      `json:"port"`
	Timeout   Duration `json:"timeout"`
	Retries   int      `json:"retries"`
	V3User    string   `json:"v3User,omitempty"`
	V3Level   string   `json:"v3Level,omitempty"`
	V3Auth    string   `json:"v3Auth,omitempty"`
	V3Priv    string   `json:"v3Priv,omitempty"`
}

type Discovery struct {
	Concurrency  int      `json:"concurrency"`
	Rate         int      `json:"rate"`
	MaxHosts     int      `json:"maxHosts"`
	ProbeTimeout Duration `json:"probeTimeout"`
}

func Default() Config {
	return Config{
		Targets:          []string{},
		Exclude:          []string{},
		SNMP:             SNMP{Version: "2c", Community: "public", Port: 161, Timeout: Duration(3 * time.Second), Retries: 1},
		Discovery:        Discovery{Concurrency: 16, Rate: 50, MaxHosts: 1024, ProbeTimeout: Duration(time.Second)},
		ReadInterval:     Duration(time.Hour),
		DiscoverInterval: Duration(4 * time.Hour),
		ArchiveDays:      30,
	}
}

// Load reads the file over the defaults, so that a setting left out keeps its default value. An
// unknown setting is refused: it is most likely a typo.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	c := Default()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("%s illisible : %v", path, err)
	}
	return c, nil
}

// Save writes the file for its owner only, since it holds the SNMP community.
func Save(path string, c Config) error {
	if c.Targets == nil {
		c.Targets = []string{}
	}
	if c.Exclude == nil {
		c.Exclude = []string{}
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, append(data, '\n'))
}

// Validate checks every setting and names the faulty one as it is written in the file.
func (c Config) Validate() error {
	if _, err := discovery.Parse(c.Targets, c.Discovery.MaxHosts); err != nil {
		return fmt.Errorf("targets : %w", err)
	}
	if _, err := discovery.ParseExclude(c.Exclude); err != nil {
		return fmt.Errorf("exclude : %w", err)
	}
	s := c.SNMP
	switch s.Version {
	case "1", "2c":
	case "3":
		if s.V3User == "" {
			return errors.New("snmp.v3User : utilisateur SNMPv3 manquant")
		}
		if !oneOf(strings.ToLower(s.V3Level), "", "noauthnopriv", "authnopriv", "authpriv") {
			return fmt.Errorf("snmp.v3Level : %q inconnu (noAuthNoPriv, authNoPriv ou authPriv)", s.V3Level)
		}
		if !oneOf(strings.ToUpper(s.V3Auth), "", "MD5", "SHA", "SHA224", "SHA256", "SHA384", "SHA512") {
			return fmt.Errorf("snmp.v3Auth : %q inconnu (MD5, SHA, SHA224, SHA256, SHA384, SHA512)", s.V3Auth)
		}
		if !oneOf(strings.ToUpper(s.V3Priv), "", "DES", "AES", "AES192", "AES256", "AES192C", "AES256C") {
			return fmt.Errorf("snmp.v3Priv : %q inconnu (DES, AES, AES192, AES256)", s.V3Priv)
		}
	default:
		return fmt.Errorf("snmp.version : %q inconnue (1, 2c ou 3)", s.Version)
	}
	if s.Port < 1 || s.Port > 65535 {
		return fmt.Errorf("snmp.port : %d hors limites", s.Port)
	}
	if !between(s.Timeout, 100*time.Millisecond, time.Minute) {
		return errors.New("snmp.timeout : entre 100ms et 1m")
	}
	if s.Retries < 0 || s.Retries > 5 {
		return errors.New("snmp.retries : entre 0 et 5")
	}
	d := c.Discovery
	if d.Concurrency < 1 || d.Concurrency > 256 {
		return errors.New("discovery.concurrency : entre 1 et 256")
	}
	if d.Rate < 0 || d.Rate > 1000 {
		return errors.New("discovery.rate : entre 0 (sans limite) et 1000")
	}
	if d.MaxHosts < 1 || d.MaxHosts > 65536 {
		return errors.New("discovery.maxHosts : entre 1 et 65536")
	}
	if !between(d.ProbeTimeout, 100*time.Millisecond, 30*time.Second) {
		return errors.New("discovery.probeTimeout : entre 100ms et 30s")
	}
	if c.Server != "" {
		if _, err := upload.Endpoint(c.Server, c.AllowHTTP); err != nil {
			return fmt.Errorf("server : %w", err)
		}
	}
	if c.Proxy != "" {
		if _, err := upload.ProxyURL(c.Proxy, ""); err != nil {
			return fmt.Errorf("proxy : %w", err)
		}
	}
	const week = 7 * 24 * time.Hour
	if !between(c.ReadInterval, time.Minute, week) {
		return errors.New("readInterval : entre 1m et 168h")
	}
	if !between(c.DiscoverInterval, time.Duration(c.ReadInterval), week) {
		return errors.New("discoverInterval : au moins readInterval, au plus 168h")
	}
	if c.ArchiveDays < 0 || c.ArchiveDays > 3650 {
		return errors.New("archiveDays : entre 0 et 3650")
	}
	if c.Server == "" && c.ArchiveDays == 0 {
		return errors.New("archiveDays : sans plateforme (server), les relevés doivent être gardés au moins un jour")
	}
	return nil
}

func oneOf(s string, values ...string) bool {
	for _, v := range values {
		if s == v {
			return true
		}
	}
	return false
}

func between(d Duration, lo, hi time.Duration) bool {
	return time.Duration(d) >= lo && time.Duration(d) <= hi
}

// Duration is written "1h", "30m" or "3s" in the file.
type Duration time.Duration

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(FormatDuration(time.Duration(d)))
}

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return errors.New(`durée attendue entre guillemets, par exemple "1h" ou "30m"`)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf(`durée invalide : %q (exemples : "1h", "30m")`, s)
	}
	*d = Duration(v)
	return nil
}

// FormatDuration writes 1h0m0s as 1h and 1h30m0s as 1h30m.
func FormatDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// The secrets sit in their own files next to the config file, readable by the service account and
// the administrators only.
const (
	TokenFile     = "token"
	V3AuthFile    = "v3-auth-pass"
	V3PrivFile    = "v3-priv-pass"
	ProxyPassFile = "proxy-pass"
)

// WriteSecret stores a secret in dir; an empty value removes it.
func WriteSecret(dir, name, value string) error {
	path := filepath.Join(dir, name)
	if value == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return writeFile(path, []byte(value+"\n"))
}

// ReadSecret returns a secret, or "" when there is none.
func ReadSecret(dir, name string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return strings.TrimSpace(string(data)), err
}

// writeFile writes under a temporary name, created for the owner only, then renames.
func writeFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		os.Remove(f.Name())
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		os.Remove(f.Name())
		return err
	}
	return nil
}

// SecureDir creates dir, or takes an existing one, and leaves it to the service account and the
// administrators alone. An existing folder is taken only when its name says it is the agent's:
// "-config /etc/printagent.json" or "-data C:\ProgramData" would otherwise lock the whole of /etc
// or ProgramData away from the system.
func SecureDir(dir string) error {
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case !info.IsDir():
		return fmt.Errorf("%s n'est pas un dossier", dir)
	case !strings.Contains(strings.ToLower(filepath.Base(filepath.Clean(dir))), "printagent"):
		return fmt.Errorf("%s existe déjà et n'est pas propre à printagent : ses droits seraient restreints au service. Indiquer un dossier à part, par exemple %s",
			dir, filepath.Join(dir, "printagent"))
	}
	return secureDir(dir)
}

// Paths are where the agent keeps its files when it runs as a service.
type Paths struct {
	Config string // the config file; the secrets sit next to it
	Data   string // log, archive and queue
	Bin    string // where install copies the executable
}

// DefaultPaths are the usual places of each system: %ProgramData%\printagent on Windows,
// /Library/Application Support/printagent on macOS, /etc and /var/lib on Linux.
func DefaultPaths() Paths {
	return defaultPaths(runtime.GOOS, os.Getenv)
}

func defaultPaths(goos string, getenv func(string) string) Paths {
	switch goos {
	case "windows":
		data := winPath(getenv("ProgramData"), `C:\ProgramData`) + `\printagent`
		bin := winPath(getenv("ProgramFiles"), `C:\Program Files`) + `\printagent\printagent.exe`
		return Paths{Config: data + `\config.json`, Data: data, Bin: bin}
	case "darwin":
		const dir = "/Library/Application Support/printagent"
		return Paths{Config: dir + "/config.json", Data: dir, Bin: "/usr/local/bin/printagent"}
	default:
		return Paths{Config: "/etc/printagent/config.json", Data: "/var/lib/printagent", Bin: "/usr/local/bin/printagent"}
	}
}

func winPath(base, fallback string) string {
	if base == "" {
		base = fallback
	}
	return strings.TrimRight(base, `\`)
}

// UserDataDir is where "printagent run" keeps its queue and archive by default: it runs as the
// user, who may not write in the folders of the service.
func UserDataDir() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "printagent-data"
	}
	return filepath.Join(dir, "printagent")
}
