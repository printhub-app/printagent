// Package upload sends readings to the platform: POST /api/agent/v1/readings, authenticated by the
// token of the agent. It is the only network traffic of the agent besides SNMP to the printers.
package upload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/printhub-app/printagent/internal/printer"
)

const (
	endpointPath = "/api/agent/v1/readings"
	// The platform takes up to 500 readings and 5 MB per request.
	defaultBatchSize = 200
	maxBodyBytes     = 4 << 20
)

var ErrUnauthorized = errors.New("jeton refusé par la plateforme (inconnu ou révoqué)")

type Config struct {
	Endpoint  string
	Token     string
	Version   string
	BatchSize int
	Timeout   time.Duration
	Retries   int
	// Proxy for the upload, when the network of the client requires one. Without it, the proxy of
	// the environment (HTTPS_PROXY, NO_PROXY) applies. SNMP never goes through a proxy.
	Proxy  *url.URL
	Client *http.Client
	// Sleep waits between attempts; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
}

type Result struct {
	Sent     int
	Accepted int
	Rejected int
	// Ignored readings are set aside by the platform, the serial number of their printer being
	// blacklisted: neither accepted nor in Errors.
	Ignored int
	Errors  []ItemError
}

// ItemError is a reading the platform refused, with its index in the slice given to Send.
type ItemError struct {
	Index   int    `json:"index"`
	Message string `json:"message"`
}

// Endpoint checks the platform address and returns the URL readings are posted to. The token
// travels with every request, so plain HTTP is refused unless the server is on this machine or
// allowHTTP is set for a test network.
func Endpoint(server string, allowHTTP bool) (string, error) {
	u, err := url.Parse(strings.TrimSpace(server))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("adresse de la plateforme invalide : %q (exemple : https://printhub.exemple.fr)", server)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !allowHTTP && !isLoopback(u.Hostname()) {
			return "", fmt.Errorf("%s : le jeton circulerait en clair, utiliser https (ou -allow-http sur un réseau de test)", u.Host)
		}
	default:
		return "", fmt.Errorf("adresse de la plateforme invalide : %q (http ou https)", server)
	}
	u.Path = strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), endpointPath) + endpointPath
	u.RawQuery, u.Fragment = "", ""
	return u.String(), nil
}

// ProxyURL checks a proxy address (http, https or socks5) and adds its password, which is never
// written in the address itself, so that it stays out of the configuration and the command line.
func ProxyURL(raw, password string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return nil, fmt.Errorf("proxy invalide : %q (exemple : http://proxy.exemple.fr:3128)", raw)
	}
	switch u.Scheme {
	case "http", "https", "socks5":
	default:
		return nil, fmt.Errorf("proxy invalide : %q (http, https ou socks5)", raw)
	}
	if _, set := u.User.Password(); set {
		return nil, errors.New("proxy : le mot de passe ne s'écrit pas dans l'adresse, utiliser la variable PRINTAGENT_PROXY_PASS")
	}
	if password != "" {
		if u.User.Username() == "" {
			return nil, errors.New("proxy : mot de passe sans utilisateur (exemple : http://agent@proxy.exemple.fr:3128)")
		}
		u.User = url.UserPassword(u.User.Username(), password)
	}
	u.Path = ""
	return u, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Send posts the readings in batches. It stops at the first batch the platform will not take; the
// result then counts what was sent before.
func Send(ctx context.Context, cfg Config, readings []printer.Reading) (Result, error) {
	cfg = withDefaults(cfg)
	var res Result
	for start := 0; start < len(readings); {
		batch := readings[start:min(start+cfg.BatchSize, len(readings))]
		body, n, err := encode(cfg.Version, batch)
		if err != nil {
			return res, err
		}
		reply, err := postWithRetries(ctx, cfg, body)
		if err != nil {
			return res, err
		}
		res.Sent += n
		res.Accepted += reply.Accepted
		res.Rejected += reply.Rejected
		res.Ignored += reply.Ignored
		for _, e := range reply.Errors {
			res.Errors = append(res.Errors, ItemError{Index: start + e.Index, Message: e.Message})
		}
		start += n
	}
	return res, nil
}

// Check posts an empty batch, once, to see that the platform answers at this address and takes the
// token. The platform checks the token before it reads the body; an empty batch only records the
// contact of the agent.
func Check(ctx context.Context, cfg Config) error {
	cfg.Retries = 0
	cfg = withDefaults(cfg)
	body, _, err := encode(cfg.Version, []printer.Reading{})
	if err != nil {
		return err
	}
	_, err = postWithRetries(ctx, cfg, body)
	return err
}

// noRedirect keeps the token where it was meant to go: a redirect could take it to plain HTTP, and
// a POST that follows one turns into a GET without its body anyway. The redirect is reported
// instead, with the address to give.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func withDefaults(cfg Config) Config {
	if cfg.BatchSize <= 0 || cfg.BatchSize > 500 {
		cfg.BatchSize = defaultBatchSize
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	if cfg.Retries < 0 {
		cfg.Retries = 0
	}
	if cfg.Client == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.Proxy = http.ProxyFromEnvironment
		if cfg.Proxy != nil {
			t.Proxy = http.ProxyURL(cfg.Proxy)
		}
		cfg.Client = &http.Client{Timeout: cfg.Timeout, Transport: t, CheckRedirect: noRedirect}
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleep
	}
	return cfg
}

type agentInfo struct {
	Version  string `json:"version,omitempty"`
	Hostname string `json:"hostname,omitempty"`
	OS       string `json:"os,omitempty"`
}

type payload struct {
	Agent    agentInfo         `json:"agent"`
	Readings []printer.Reading `json:"readings"`
}

// encode returns the body for the first readings of batch that fit under the size limit (at
// least one), and how many it holds.
func encode(version string, batch []printer.Reading) ([]byte, int, error) {
	host, _ := os.Hostname()
	info := agentInfo{Version: version, Hostname: host, OS: runtime.GOOS + " " + runtime.GOARCH}
	for n := len(batch); ; n = (n + 1) / 2 {
		body, err := json.Marshal(payload{Agent: info, Readings: batch[:n]})
		if err != nil {
			return nil, 0, err
		}
		if len(body) <= maxBodyBytes || n == 1 {
			return body, n, nil
		}
	}
}

type reply struct {
	Accepted int         `json:"accepted"`
	Rejected int         `json:"rejected"`
	Ignored  int         `json:"ignored"`
	Errors   []ItemError `json:"errors"`
}

type retryable struct {
	err   error
	after time.Duration
}

func (r retryable) Error() string { return r.err.Error() }

func postWithRetries(ctx context.Context, cfg Config, body []byte) (reply, error) {
	backoff := 2 * time.Second
	for attempt := 0; ; attempt++ {
		rep, err := post(ctx, cfg, body)
		var again retryable
		if err == nil || !errors.As(err, &again) || attempt >= cfg.Retries {
			if errors.As(err, &again) {
				err = again.err
			}
			return rep, err
		}
		wait := backoff
		if again.after > 0 {
			wait = again.after
		}
		if err := cfg.Sleep(ctx, wait); err != nil {
			return reply{}, err
		}
		backoff *= 2
	}
}

func post(ctx context.Context, cfg Config, body []byte) (reply, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return reply{}, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("github.com/printhub-app/printagent/%s (%s; %s)", cfg.Version, runtime.GOOS, runtime.GOARCH))
	resp, err := cfg.Client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return reply{}, ctx.Err()
		}
		return reply{}, retryable{err: fmt.Errorf("plateforme injoignable : %w", err)}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	switch {
	case resp.StatusCode == http.StatusOK:
		var rep reply
		if err := json.Unmarshal(data, &rep); err != nil {
			return reply{}, fmt.Errorf("réponse illisible de la plateforme : %w", err)
		}
		return rep, nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return reply{}, ErrUnauthorized
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return reply{}, fmt.Errorf("plateforme : réponse HTTP %d, redirection vers %q : indiquer directement cette adresse", resp.StatusCode, resp.Header.Get("Location"))
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return reply{}, retryable{err: statusError(resp.StatusCode, data), after: retryAfter(resp.Header.Get("Retry-After"))}
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusRequestEntityTooLarge ||
		resp.StatusCode == http.StatusUnprocessableEntity:
		return reply{}, refused{statusError(resp.StatusCode, data)}
	default:
		return reply{}, statusError(resp.StatusCode, data)
	}
}

// refused is an answer the platform would give again to the same body: a batch it cannot read or
// that is too large. Retrying it would block what comes after it, so it tells it is permanent.
type refused struct{ err error }

func (r refused) Error() string   { return r.err.Error() }
func (r refused) Unwrap() error   { return r.err }
func (r refused) Permanent() bool { return true }

func statusError(status int, body []byte) error {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &parsed) == nil && parsed.Error.Message != "" {
		return fmt.Errorf("plateforme : %s (HTTP %d)", parsed.Error.Message, status)
	}
	return fmt.Errorf("plateforme : réponse HTTP %d", status)
}

func retryAfter(header string) time.Duration {
	if s, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && s > 0 && s <= 300 {
		return time.Duration(s) * time.Second
	}
	return 0
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
