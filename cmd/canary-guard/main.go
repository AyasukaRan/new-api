// canary-guard admits a small, already sampled set of stateless requests to a
// private satellite. It never authenticates, settles, or retries model requests.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"math/rand/v2"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
)

const inspectionLimit = 2 << 20
const hopHeader = "X-New-Api-Canary-Hop"

type configuration struct {
	listen              string
	home, local, health *url.URL
	edges               map[netip.Addr]bool
	models              map[string]bool
	readyFile           string
	homeTLS             *tls.Config
	directOffload       bool
	samplePercent       int
	healthListen        string
}

// Literal addresses prevent DNS rebinding; HTTP is intended for a private
// network or a loopback TLS adapter. Cross-host production traffic uses mTLS.
func privateOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("invalid private origin")
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || ip.Zone() != "" || (!ip.IsPrivate() && !ip.IsLoopback()) {
		return nil, errors.New("private literal origin required")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, errors.New("invalid origin port")
		}
	}
	u.Path = ""
	return u, nil
}

func readConfiguration() (configuration, error) {
	c := configuration{listen: os.Getenv("CANARY_LISTEN"), readyFile: os.Getenv("CANARY_READY_FILE"), edges: map[netip.Addr]bool{}, models: map[string]bool{}, samplePercent: 100}
	host, port, err := net.SplitHostPort(c.listen)
	ip, ipErr := netip.ParseAddr(host)
	p, portErr := strconv.Atoi(port)
	if err != nil || ipErr != nil || ip.Zone() != "" || (!ip.IsPrivate() && !ip.IsLoopback()) || portErr != nil || p < 1 || p > 65535 {
		return c, errors.New("explicit private listen address required")
	}
	if raw := os.Getenv("CANARY_DIRECT_OFFLOAD"); raw != "" {
		c.directOffload, err = strconv.ParseBool(raw)
		if err != nil {
			return c, errors.New("invalid direct offload mode")
		}
	}
	if raw := os.Getenv("CANARY_SAMPLE_PERCENT"); raw != "" {
		c.samplePercent, err = strconv.Atoi(raw)
		if err != nil || c.samplePercent < 0 || c.samplePercent > 100 || (!c.directOffload && c.samplePercent != 100) {
			return c, errors.New("invalid sample percentage")
		}
	}
	c.healthListen = os.Getenv("CANARY_HEALTH_LISTEN")
	if c.directOffload {
		if os.Getenv("CANARY_SAMPLE_PERCENT") == "" {
			return c, errors.New("direct offload requires an explicit sample percentage")
		}
		healthHost, healthPort, splitErr := net.SplitHostPort(c.healthListen)
		healthIP, addressErr := netip.ParseAddr(healthHost)
		healthNumber, numberErr := strconv.Atoi(healthPort)
		if splitErr != nil || addressErr != nil || healthIP.Zone() != "" || (!healthIP.IsPrivate() && !healthIP.IsLoopback()) || numberErr != nil || healthNumber < 1 || healthNumber > 65535 || c.healthListen == c.listen {
			return c, errors.New("distinct private health listen address required")
		}
	} else if c.healthListen != "" {
		return c, errors.New("separate health listener requires direct offload mode")
	}
	c.home, err = privateOrigin(os.Getenv("CANARY_HOME_URL"))
	if err != nil {
		return c, err
	}
	c.local, err = privateOrigin(os.Getenv("CANARY_LOCAL_URL"))
	if err != nil {
		return c, err
	}
	if c.home.String() == c.local.String() {
		return c, errors.New("distinct origins required")
	}
	for value := range strings.SplitSeq(os.Getenv("CANARY_TRUSTED_EDGE_IPS"), ",") {
		address, err := netip.ParseAddr(strings.TrimSpace(value))
		if err != nil || address.Zone() != "" || (!address.IsPrivate() && !address.IsLoopback()) {
			return c, errors.New("exact private edge addresses required")
		}
		c.edges[address.Unmap()] = true
	}
	for value := range strings.SplitSeq(os.Getenv("CANARY_MODELS"), ",") {
		model := strings.TrimSpace(value)
		if model == "" || len(model) > 256 || strings.ContainsAny(model, "*\r\n") {
			return c, errors.New("explicit model allowlist required")
		}
		c.models[model] = true
	}
	health := *c.local
	health.Path = "/internal/health"
	c.health = &health
	if raw := os.Getenv("CANARY_LOCAL_HEALTH_URL"); raw != "" {
		c.health, err = url.Parse(raw)
		if err != nil || c.health.Scheme != c.local.Scheme || c.health.Host != c.local.Host || c.health.User != nil || !strings.HasPrefix(c.health.Path, "/") || c.health.RawQuery != "" || c.health.Fragment != "" {
			return c, errors.New("health must use the local origin")
		}
	}
	ca, cert, key := os.Getenv("CANARY_HOME_CA_FILE"), os.Getenv("CANARY_HOME_CERT_FILE"), os.Getenv("CANARY_HOME_KEY_FILE")
	if c.home.Scheme == "https" || ca != "" || cert != "" || key != "" {
		if c.home.Scheme != "https" || ca == "" || cert == "" || key == "" {
			return c, errors.New("home TLS requires CA and client key pair")
		}
		pem, err := os.ReadFile(ca)
		if err != nil {
			return c, errors.New("home CA unavailable")
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return c, errors.New("home CA invalid")
		}
		pair, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return c, errors.New("home client certificate unavailable")
		}
		c.homeTLS = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, Certificates: []tls.Certificate{pair}}
	}
	return c, nil
}

// The same bytes reach the chosen gateway. This parser only decides eligibility;
// duplicate keys, unknown fields, and server-side resource references stay home.
func statelessChat(body []byte, models map[string]bool) bool {
	if !utf8.Valid(body) || !ojson.ValidBytes(body) {
		return false
	}
	root := ojson.ParseBytes(body)
	if !root.IsObject() || !uniqueJSON(root, 0) || !models[root.Get("model").String()] {
		return false
	}
	valid := true
	root.ForEach(func(key, value ojson.Result) bool {
		switch key.String() {
		case "model", "messages", "stream", "stream_options", "temperature", "top_p", "top_k", "min_p", "max_tokens", "max_completion_tokens", "presence_penalty", "frequency_penalty", "repetition_penalty", "n", "stop", "seed", "logprobs", "top_logprobs", "logit_bias", "reasoning_effort", "thinking", "enable_thinking", "response_format", "tools", "tool_choice", "parallel_tool_calls", "user":
		default:
			valid = false
		}
		return valid
	})
	if !valid {
		return false
	}
	if tools := root.Get("tools"); tools.Exists() {
		if !tools.IsArray() {
			return false
		}
		for _, tool := range tools.Array() {
			if !tool.IsObject() || tool.Get("type").String() != "function" || !tool.Get("function").IsObject() {
				return false
			}
		}
	}
	messages := root.Get("messages")
	if !messages.IsArray() || len(messages.Array()) == 0 {
		return false
	}
	hasUser := false
	for _, message := range messages.Array() {
		if !message.IsObject() {
			return false
		}
		switch message.Get("role").String() {
		case "user":
			hasUser = true
		case "system", "developer", "assistant", "tool":
		default:
			return false
		}
		message.ForEach(func(key, value ojson.Result) bool {
			switch key.String() {
			case "role", "content", "name", "tool_calls", "tool_call_id", "reasoning_content":
			default:
				valid = false
			}
			return valid
		})
		if !valid {
			return false
		}
		content := message.Get("content")
		if content.Type == ojson.String {
			continue
		}
		if content.IsArray() {
			for _, block := range content.Array() {
				if !block.IsObject() || block.Get("type").String() != "text" || block.Get("text").Type != ojson.String {
					return false
				}
				block.ForEach(func(key, value ojson.Result) bool {
					valid = key.String() == "type" || key.String() == "text"
					return valid
				})
				if !valid {
					return false
				}
			}
			continue
		}
		if content.Type != ojson.Null || message.Get("role").String() != "assistant" || !message.Get("tool_calls").IsArray() {
			return false
		}
	}
	return hasUser
}

func uniqueJSON(value ojson.Result, depth int) bool {
	if depth > 64 {
		return false
	}
	if !value.IsObject() && !value.IsArray() {
		return true
	}
	seen := map[string]bool{}
	valid := true
	value.ForEach(func(key, child ojson.Result) bool {
		if value.IsObject() {
			name := key.String()
			if seen[name] {
				valid = false
				return false
			}
			seen[name] = true
			switch strings.ToLower(name) {
			case "file_id", "input_file_id", "previous_response_id", "conversation", "conversation_id", "task_id", "cachedcontent", "cached_content", "store", "background", "cache_control", "prompt_cache_key":
				valid = false
				return false
			}
		}
		valid = uniqueJSON(child, depth+1)
		return valid
	})
	return valid
}

type replayPrefix struct {
	io.Reader
	io.Closer
}

type guard struct {
	config                                        configuration
	home, local                                   *httputil.ReverseProxy
	readyUntil                                    atomic.Int64
	active, sentHome, sentLocal, failed, rejected atomic.Int64
}

func transport(tlsConfig *tls.Config) *http.Transport {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	return &http.Transport{
		Proxy: nil, DialContext: (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig: tlsConfig, TLSHandshakeTimeout: 5 * time.Second,
		DisableKeepAlives: true, DisableCompression: true, Protocols: protocols,
		MaxResponseHeaderBytes: 1 << 20,
	}
}

func newGuard(config configuration) *guard {
	g := &guard{config: config}
	for _, destination := range []struct {
		name string
		url  *url.URL
		tls  *tls.Config
	}{{"home", config.home, config.homeTLS}, {"local", config.local, nil}} {
		upstreamTransport := transport(destination.tls)
		if config.directOffload {
			// Match the existing Caddy edge limit. Transport allocates only for
			// received headers, unlike a fixed per-request proxy header buffer.
			upstreamTransport.MaxResponseHeaderBytes = 10 << 20
		}
		proxy := &httputil.ReverseProxy{
			Transport: upstreamTransport, FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0),
			Rewrite: func(p *httputil.ProxyRequest) {
				p.Out.URL.Scheme, p.Out.URL.Host = destination.url.Scheme, destination.url.Host
				p.Out.URL.User = nil
				p.Out.Host = p.In.Host
				p.Out.GetBody = nil
				if config.directOffload {
					p.Out.URL.RawQuery = p.In.URL.RawQuery
					if destination.name == "home" {
						// Rewrite removes these headers before calling us. Local
						// bypass preserves the trusted edge's exact metadata.
						for _, key := range []string{"Forwarded", "X-Forwarded-Host", "X-Forwarded-For", "X-Real-IP", "X-Forwarded-Proto"} {
							key = http.CanonicalHeaderKey(key)
							if values, ok := p.In.Header[key]; ok {
								p.Out.Header[key] = slices.Clone(values)
							}
						}
						return
					}
				}
				p.Out.Header.Set("X-Forwarded-Host", p.In.Host)
				p.Out.Header.Set("X-Forwarded-For", p.In.Header.Get("X-Forwarded-For"))
				p.Out.Header.Set("X-Real-IP", p.In.Header.Get("X-Forwarded-For"))
				p.Out.Header.Set("X-Forwarded-Proto", p.In.Header.Get("X-Forwarded-Proto"))
				p.Out.Header.Set(hopHeader, destination.name)
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				g.failed.Add(1)
				if destination.name == "local" {
					g.readyUntil.Store(0)
				}
				if r.Context().Err() == nil {
					w.WriteHeader(http.StatusBadGateway)
				}
			},
		}
		if destination.name == "home" {
			g.home = proxy
		} else {
			g.local = proxy
		}
	}
	return g
}

func (g *guard) localReady() bool { return time.Now().UnixNano() < g.readyUntil.Load() }

func (g *guard) probeLocal(ctx context.Context, client *http.Client) bool {
	if g.config.readyFile != "" {
		info, err := os.Stat(g.config.readyFile)
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, g.config.health.String(), nil)
	if err != nil {
		return false
	}
	response, err := client.Do(request)
	if response != nil {
		defer response.Body.Close()
	}
	return err == nil && response.StatusCode == http.StatusOK
}

func (g *guard) healthLoop(ctx context.Context) {
	client := &http.Client{Transport: transport(nil), Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		ready := g.probeLocal(ctx, client)
		if ready {
			g.readyUntil.Store(time.Now().Add(5 * time.Second).UnixNano())
		} else {
			g.readyUntil.Store(0)
		}
		select {
		case <-ctx.Done():
			g.readyUntil.Store(0)
			return
		case <-ticker.C:
		}
	}
}

func (g *guard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	peer, ipErr := netip.ParseAddr(host)
	trusted := err == nil && ipErr == nil && g.config.edges[peer.Unmap()]
	if !g.config.directOffload && r.URL.Path == "/internal/health" && r.Method == http.MethodGet && (trusted || ipErr == nil && peer.IsLoopback()) {
		g.serveHealth(w, r)
		return
	}
	if !trusted {
		g.rejected.Add(1)
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if g.config.directOffload && r.URL.Path == "/internal/metrics" {
		// The helper occupies the inactive slot. Serving the active gateway's
		// metrics here would make the two fixed scrape targets count it twice.
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if !g.config.directOffload && len(r.Header.Values(hopHeader)) != 0 {
		g.rejected.Add(1)
		w.WriteHeader(http.StatusLoopDetected)
		return
	}
	g.active.Add(1)
	defer g.active.Add(-1)
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	candidate := g.localReady() && r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions" && r.URL.RawPath == "" && r.Header.Get("Content-Encoding") == "" && r.Header.Get("Upgrade") == "" && mediaType == "application/json" && r.ContentLength <= inspectionLimit && r.Body != nil
	if g.config.directOffload && (!candidate || r.ContentLength <= 0 || len(r.Header.Values(hopHeader)) != 0 || rand.IntN(100) >= g.config.samplePercent) {
		g.sentHome.Add(1)
		g.home.ServeHTTP(w, r)
		return
	}
	clientIP, err := netip.ParseAddr(r.Header.Get("X-Forwarded-For"))
	proto := r.Header.Get("X-Forwarded-Proto")
	if err != nil || clientIP.Zone() != "" || (proto != "http" && proto != "https") || len(r.Header.Values("X-Forwarded-For")) != 1 || len(r.Header.Values("X-Forwarded-Proto")) != 1 {
		if g.config.directOffload {
			g.sentHome.Add(1)
			g.home.ServeHTTP(w, r)
			return
		}
		g.rejected.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	local := false
	if candidate {
		original := r.Body
		prefix, readErr := io.ReadAll(io.LimitReader(original, inspectionLimit+1))
		r.Body = replayPrefix{Reader: io.MultiReader(bytes.NewReader(prefix), original), Closer: original}
		if readErr != nil {
			// No gateway has received any bytes. A broken client upload cannot be
			// repaired by sending an apparently complete, shortened JSON body.
			if r.Context().Err() == nil {
				w.WriteHeader(http.StatusBadRequest)
			}
			return
		}
		local = len(prefix) <= inspectionLimit && statelessChat(prefix, g.config.models) && g.localReady()
	}
	if local {
		g.sentLocal.Add(1)
		g.local.ServeHTTP(w, r)
	} else {
		g.sentHome.Add(1)
		g.home.ServeHTTP(w, r)
	}
}

func (g *guard) serveHealth(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	peer, ipErr := netip.ParseAddr(host)
	if err != nil || ipErr != nil || (!peer.IsLoopback() && !g.config.edges[peer.Unmap()]) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet || r.URL.Path != "/internal/health" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	body, _ := common.Marshal(map[string]any{"local_ready": g.localReady(), "active": g.active.Load(), "home": g.sentHome.Load(), "local": g.sentLocal.Load(), "failed": g.failed.Load(), "rejected": g.rejected.Load()})
	_, _ = w.Write(body)
}

func main() {
	config, err := readConfiguration()
	if err != nil {
		log.Print("canary guard configuration rejected")
		os.Exit(1)
	}
	g := newGuard(config)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	healthDone := make(chan struct{})
	go func() { defer close(healthDone); g.healthLoop(ctx) }()
	servers := []*http.Server{{Addr: config.listen, Handler: g, ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 64 << 10, ErrorLog: log.New(io.Discard, "", 0)}}
	if config.directOffload {
		servers = append(servers, &http.Server{Addr: config.healthListen, Handler: http.HandlerFunc(g.serveHealth), ReadHeaderTimeout: 2 * time.Second, MaxHeaderBytes: 4 << 10, ErrorLog: log.New(io.Discard, "", 0)})
	}
	listeners := make([]net.Listener, 0, len(servers))
	for _, server := range servers {
		listener, err := net.Listen("tcp", server.Addr)
		if err != nil {
			for _, opened := range listeners {
				_ = opened.Close()
			}
			log.Print("canary guard listener unavailable")
			stop()
			<-healthDone
			os.Exit(1)
		}
		listeners = append(listeners, listener)
	}
	var serving sync.WaitGroup
	serveDone := make(chan struct{})
	for i, server := range servers {
		serving.Go(func() {
			if err := server.Serve(listeners[i]); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Print("canary guard listener failed")
				stop()
			}
		})
	}
	go func() { serving.Wait(); close(serveDone) }()
	<-ctx.Done()
	g.readyUntil.Store(0)
	// Retirement follows edge drain. Never force-close a live model response.
	for _, server := range servers {
		_ = server.Shutdown(context.Background())
	}
	for g.active.Load() != 0 {
		time.Sleep(50 * time.Millisecond)
	}
	<-serveDone
	<-healthDone
}
