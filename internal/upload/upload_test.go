package upload

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/printhub-app/printagent/internal/printer"
)

func TestEndpoint(t *testing.T) {
	ok := map[string]string{
		"https://printhub.example.com":              "https://printhub.example.com/api/agent/v1/readings",
		"https://example.com/printhub/":             "https://example.com/printhub/api/agent/v1/readings",
		"https://example.com/api/agent/v1/readings": "https://example.com/api/agent/v1/readings",
		"http://127.0.0.1:8787":                     "http://127.0.0.1:8787/api/agent/v1/readings",
		"http://localhost:8787?x=1":                 "http://localhost:8787/api/agent/v1/readings",
	}
	for in, want := range ok {
		if got, err := Endpoint(in, false); err != nil || got != want {
			t.Errorf("Endpoint(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"http://192.168.1.10:8787", "ftp://example.com", "example.com", ""} {
		if _, err := Endpoint(in, false); err == nil {
			t.Errorf("Endpoint(%q) should be refused", in)
		}
	}
	if _, err := Endpoint("http://192.168.1.10:8787", true); err != nil {
		t.Errorf("-allow-http should accept a test server: %v", err)
	}
}

type fakePlatform struct {
	mu       sync.Mutex
	statuses []int // replies to give, in order; 200 once exhausted
	bodies   []payload
	headers  []http.Header
}

func (f *fakePlatform) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.headers = append(f.headers, r.Header.Clone())
	var p payload
	_ = json.NewDecoder(r.Body).Decode(&p)
	status := http.StatusOK
	if len(f.statuses) > 0 {
		status, f.statuses = f.statuses[0], f.statuses[1:]
	}
	if status != http.StatusOK {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"message":"Refusé pour le test."}}`))
		return
	}
	f.bodies = append(f.bodies, p)
	// The second reading of each batch is refused, to check how indexes are mapped back.
	rejected := []ItemError{}
	if len(p.Readings) > 1 {
		rejected = append(rejected, ItemError{Index: 1, Message: "collectedAt : date dans le futur"})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"received": len(p.Readings), "accepted": len(p.Readings) - len(rejected), "rejected": len(rejected), "errors": rejected,
	})
}

func readings(n int) []printer.Reading {
	out := make([]printer.Reading, n)
	for i := range out {
		out[i] = printer.Reading{Address: "10.0.0." + string(rune('1'+i)), Reachable: true, Counters: []printer.Counter{}, Supplies: []printer.Supply{}}
	}
	return out
}

func config(t *testing.T, platform *fakePlatform) (Config, *[]time.Duration) {
	t.Helper()
	srv := httptest.NewServer(platform)
	t.Cleanup(srv.Close)
	waits := &[]time.Duration{}
	return Config{
		Endpoint:  srv.URL + endpointPath,
		Token:     "pha_test_token",
		Version:   "0.2.0-test",
		BatchSize: 2,
		Retries:   2,
		Sleep:     func(_ context.Context, d time.Duration) error { *waits = append(*waits, d); return nil },
	}, waits
}

func TestSendInBatches(t *testing.T) {
	platform := &fakePlatform{}
	cfg, _ := config(t, platform)
	res, err := Send(context.Background(), cfg, readings(5))
	if err != nil {
		t.Fatal(err)
	}
	if len(platform.bodies) != 3 || res.Sent != 5 || res.Accepted != 3 || res.Rejected != 2 {
		t.Fatalf("batches=%d result=%+v", len(platform.bodies), res)
	}
	if res.Errors[0].Index != 1 || res.Errors[1].Index != 3 {
		t.Errorf("refused readings should keep their index in the whole list: %+v", res.Errors)
	}
	h := platform.headers[0]
	if h.Get("Authorization") != "Bearer pha_test_token" || !strings.HasPrefix(h.Get("User-Agent"), "github.com/printhub-app/printagent/0.2.0-test (") {
		t.Errorf("headers = %v", h)
	}
	if platform.bodies[0].Agent.Version != "0.2.0-test" || platform.bodies[0].Agent.OS == "" {
		t.Errorf("agent info = %+v", platform.bodies[0].Agent)
	}
}

func TestIgnoredReadings(t *testing.T) {
	var mu sync.Mutex
	answers := []string{
		`{"received":2,"accepted":1,"rejected":0,"ignored":1,"errors":[]}`,
		`{"received":2,"accepted":2,"rejected":0,"errors":[]}`, // an older platform does not say
		`{"received":1,"accepted":0,"rejected":0,"ignored":1,"errors":[]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = w.Write([]byte(answers[0]))
		answers = answers[1:]
	}))
	defer srv.Close()
	cfg := Config{Endpoint: srv.URL + endpointPath, Token: "pha_test_token", BatchSize: 2}
	res, err := Send(context.Background(), cfg, readings(5))
	if err != nil {
		t.Fatal(err)
	}
	if res.Sent != 5 || res.Accepted != 3 || res.Rejected != 0 || res.Ignored != 2 || len(res.Errors) != 0 {
		t.Errorf("ignored readings should add up over the batches, as 0 when the platform does not say: %+v", res)
	}
}

func TestRetriesWhenThePlatformIsDown(t *testing.T) {
	platform := &fakePlatform{statuses: []int{http.StatusServiceUnavailable, http.StatusTooManyRequests}}
	cfg, waits := config(t, platform)
	res, err := Send(context.Background(), cfg, readings(1))
	if err != nil || res.Accepted != 1 {
		t.Fatalf("result=%+v err=%v", res, err)
	}
	if len(*waits) != 2 || (*waits)[0] != 2*time.Second || (*waits)[1] != 4*time.Second {
		t.Errorf("waits = %v", *waits)
	}

	platform = &fakePlatform{statuses: []int{500, 500, 500, 500}}
	cfg, _ = config(t, platform)
	if _, err := Send(context.Background(), cfg, readings(1)); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Errorf("should give up after the retries: %v", err)
	}
}

func TestStopsOnRefusal(t *testing.T) {
	platform := &fakePlatform{statuses: []int{http.StatusUnauthorized}}
	cfg, waits := config(t, platform)
	if _, err := Send(context.Background(), cfg, readings(3)); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("a refused token should stop at once: %v", err)
	}
	if len(*waits) != 0 || len(platform.headers) != 1 {
		t.Errorf("no retry expected: waits=%v requests=%d", *waits, len(platform.headers))
	}

	platform = &fakePlatform{statuses: []int{http.StatusOK, http.StatusBadRequest}}
	cfg, _ = config(t, platform)
	res, err := Send(context.Background(), cfg, readings(4))
	if err == nil || !strings.Contains(err.Error(), "Refusé pour le test.") || res.Sent != 2 {
		t.Errorf("a refused batch should stop the upload and tell how far it went: %+v %v", res, err)
	}
}

func TestProxyURL(t *testing.T) {
	u, err := ProxyURL("http://agent@proxy.exemple.fr:3128", "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if pass, _ := u.User.Password(); u.Host != "proxy.exemple.fr:3128" || u.User.Username() != "agent" || pass != "s3cret" {
		t.Errorf("proxy = %v", u)
	}
	if u, err := ProxyURL("socks5://proxy.exemple.fr:1080/", ""); err != nil || u.String() != "socks5://proxy.exemple.fr:1080" {
		t.Errorf("socks5 = %v, %v", u, err)
	}
	for _, bad := range []string{"proxy.exemple.fr:3128", "ftp://proxy.exemple.fr", "http://agent:s3cret@proxy.exemple.fr:3128", "http://proxy.exemple.fr/chemin", ""} {
		if _, err := ProxyURL(bad, ""); err == nil {
			t.Errorf("proxy %q should be refused", bad)
		}
	}
	if _, err := ProxyURL("http://proxy.exemple.fr:3128", "s3cret"); err == nil {
		t.Error("a password without a user should be refused")
	}
}

func TestProxySelection(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, "https://printhub.example.com/api/agent/v1/readings", nil)
	tr := withDefaults(Config{}).Client.Transport.(*http.Transport)
	if tr.Proxy == nil {
		t.Fatal("without a proxy setting, the proxy of the environment must still apply")
	}
	proxy, _ := ProxyURL("http://proxy.exemple.fr:3128", "")
	tr = withDefaults(Config{Proxy: proxy}).Client.Transport.(*http.Transport)
	if got, err := tr.Proxy(req); err != nil || got.String() != "http://proxy.exemple.fr:3128" {
		t.Errorf("explicit proxy = %v, %v", got, err)
	}
}

func TestSendThroughProxy(t *testing.T) {
	var seen []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.RequestURI+" "+r.Header.Get("Proxy-Authorization")+" "+r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"accepted":1,"rejected":0,"errors":[]}`))
	}))
	defer proxy.Close()
	p, err := ProxyURL("http://agent@"+strings.TrimPrefix(proxy.URL, "http://"), "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Endpoint: "http://printhub.invalid" + endpointPath, Token: "pha_test_token", Proxy: p}
	if res, err := Send(context.Background(), cfg, readings(1)); err != nil || res.Accepted != 1 {
		t.Fatalf("result=%+v err=%v", res, err)
	}
	// "agent:s3cret" in base64.
	want := "POST http://printhub.invalid/api/agent/v1/readings Basic YWdlbnQ6czNjcmV0 Bearer pha_test_token"
	if len(seen) != 1 || seen[0] != want {
		t.Errorf("the proxy saw %q, want %q", seen, want)
	}
}

func TestDoesNotFollowRedirects(t *testing.T) {
	var leaked bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("Authorization") != ""
	}))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+endpointPath, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	cfg := Config{Endpoint: srv.URL + endpointPath, Token: "pha_test_token"}
	_, err := Send(context.Background(), cfg, readings(1))
	if err == nil || !strings.Contains(err.Error(), target.URL) {
		t.Errorf("a redirect should be reported with its address: %v", err)
	}
	if leaked {
		t.Error("the token followed the redirect")
	}
}

func TestRefusedBatchIsPermanent(t *testing.T) {
	platform := &fakePlatform{statuses: []int{http.StatusBadRequest}}
	cfg, waits := config(t, platform)
	_, err := Send(context.Background(), cfg, readings(1))
	var p interface{ Permanent() bool }
	if !errors.As(err, &p) || !p.Permanent() || len(*waits) != 0 {
		t.Errorf("a 400 should be permanent and not retried: %v waits=%v", err, *waits)
	}
	platform = &fakePlatform{statuses: []int{500, 500, 500, 500}}
	cfg, _ = config(t, platform)
	if _, err := Send(context.Background(), cfg, readings(1)); errors.As(err, &p) {
		t.Errorf("a 500 is not permanent: %v", err)
	}
}

func TestCheck(t *testing.T) {
	f := &fakePlatform{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	endpoint, _ := Endpoint(srv.URL, false)
	cfg := Config{Endpoint: endpoint, Token: "jeton-de-test", Version: "test"}
	if err := Check(context.Background(), cfg); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(f.bodies) != 1 || f.bodies[0].Readings == nil || len(f.bodies[0].Readings) != 0 {
		t.Errorf("Check should post one empty batch, got %+v", f.bodies)
	}
	if got := f.headers[0].Get("Authorization"); got != "Bearer jeton-de-test" {
		t.Errorf("Authorization = %q", got)
	}

	f.statuses = []int{http.StatusUnauthorized}
	if err := Check(context.Background(), cfg); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("a refused token should give ErrUnauthorized, got %v", err)
	}
	// No retry: the wizard asks the person what to do instead.
	f.statuses = []int{http.StatusServiceUnavailable, http.StatusOK}
	cfg.Retries = 3
	if err := Check(context.Background(), cfg); err == nil {
		t.Error("Check should report the first failure without retrying")
	}
}
