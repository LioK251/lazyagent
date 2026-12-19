package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	maxGatewayBodySize  = 32 << 20 // 32 MiB request body buffer for transparent replay
	maxErrorInspectSize = 64 << 10 // 64 KiB error body inspection
)

var hopByHopHeaders = []string{
	"Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Te",
	"Trailers",
	"Transfer-Encoding",
	"Upgrade",
}

var balanceExhaustedMarkers = []string{
	"insufficient_quota",
	"insufficient_user_quota",
	"insufficient_balance",
	"insufficient credit",
	"out of balance",
	"quota exceeded",
	"exceeded your current quota",
	"billing_hard_limit",
	"credit balance is too low",
	"no remaining quota",
	"balance is not enough",
	"resource_exhausted",
	"额度不足",
	"余额不足",
	"配额不足",
}

type failoverGateway struct {
	server        *http.Server
	listener      net.Listener
	upstream      *url.URL
	sessionToken  string
	store         store
	baseTransport *http.Transport

	mu         sync.Mutex
	activeName string
	exhausted  map[string]bool
	balances   map[string]cachedBalance
	transports map[string]*http.Transport
}

func startFailoverGateway(s store, initial profile, baseURL string, balances map[string]cachedBalance, baseTransport *http.Transport) (*failoverGateway, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("invalid AgentRouter base_url")
	}
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(tokenBytes)
	clear(tokenBytes)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}

	if baseTransport == nil {
		baseTransport = http.DefaultTransport.(*http.Transport).Clone()
	}
	balCopy := make(map[string]cachedBalance, len(balances))
	for k, v := range balances {
		balCopy[k] = v
	}

	gw := &failoverGateway{
		listener:      ln,
		upstream:      u,
		sessionToken:  token,
		store:         s,
		baseTransport: baseTransport,
		activeName:    initial.Name,
		exhausted:     make(map[string]bool),
		balances:      balCopy,
		transports:    make(map[string]*http.Transport),
	}
	gw.server = &http.Server{
		Handler:           gw,
		ReadHeaderTimeout: 30 * time.Second,
	}
	go func() {
		_ = gw.server.Serve(ln)
	}()
	return gw, nil
}

func (g *failoverGateway) BaseURL() string {
	return "http://" + g.listener.Addr().String() + g.upstream.Path
}

func (g *failoverGateway) ActiveProfile() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.activeName
}

func (g *failoverGateway) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = g.server.Shutdown(ctx)
	g.mu.Lock()
	for _, tr := range g.transports {
		tr.CloseIdleConnections()
	}
	g.transports = nil
	g.mu.Unlock()
	if g.baseTransport != nil {
		g.baseTransport.CloseIdleConnections()
	}
}

type gatewayAuthMode int

const (
	authNone gatewayAuthMode = iota
	authBearer
	authGoogHeader
	authQueryKey
)

func (g *failoverGateway) authenticateRequest(r *http.Request) gatewayAuthMode {
	match := func(got, want string) bool {
		return len(got) == len(want) && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
	}
	if match(r.Header.Get("Authorization"), "Bearer "+g.sessionToken) {
		return authBearer
	}
	if match(r.Header.Get("x-goog-api-key"), g.sessionToken) {
		return authGoogHeader
	}
	if match(r.URL.Query().Get("key"), g.sessionToken) {
		return authQueryKey
	}
	return authNone
}

func (g *failoverGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	authMode := g.authenticateRequest(r)
	if authMode == authNone {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	var bodyBytes []byte
	if r.Body != nil {
		var err error
		bodyBytes, err = io.ReadAll(io.LimitReader(r.Body, maxGatewayBodySize+1))
		r.Body.Close()
		if err != nil {
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
		if len(bodyBytes) > maxGatewayBodySize {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
	}

	p, err := g.store.load(r.Context())
	if err != nil || len(p.Profiles) == 0 {
		http.Error(w, "no profiles available", http.StatusServiceUnavailable)
		return
	}

	maxAttempts := len(p.Profiles)
	for attempt := 0; attempt < maxAttempts; attempt++ {
		item, ok := g.pickProfile(p)
		if !ok {
			http.Error(w, "all API key profiles are exhausted", http.StatusPaymentRequired)
			return
		}
		key, err := item.decrypt()
		if err != nil {
			g.markExhausted(item.Name)
			continue
		}

		resp, err := g.forward(r.Context(), r, bodyBytes, item, string(key), authMode)
		clear(key)
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			http.Error(w, "upstream request failed", http.StatusBadGateway)
			return
		}

		shouldSwitch, bufferedBody := inspectForFailover(resp)
		if shouldSwitch {
			resp.Body.Close()
			g.markExhausted(item.Name)
			if next, hasNext := g.pickProfile(p); hasNext {
				g.setActive(next.Name)
				go func(name string) {
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					_, _ = g.store.selectProfile(ctx, name)
				}(next.Name)
				continue
			}
			// All profiles exhausted; return this last upstream error to Codex.
			copyHeaders(w.Header(), resp.Header)
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(bufferedBody)
			return
		}

		// Stream response back to Codex with immediate flushing for SSE.
		defer resp.Body.Close()
		copyHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		if len(bufferedBody) > 0 {
			_, _ = w.Write(bufferedBody)
		}
		streamResponse(w, resp.Body)
		return
	}
}

func (g *failoverGateway) pickProfile(p profiles) (profile, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()

	// 1. Prefer current active profile if it still exists and is not exhausted.
	if i := p.find(g.activeName); i >= 0 && !g.exhausted[strings.ToLower(p.Profiles[i].Name)] {
		return p.Profiles[i], true
	}

	// 2. Prefer a non-exhausted profile with known positive account balance.
	for _, item := range p.Profiles {
		if g.exhausted[strings.ToLower(item.Name)] {
			continue
		}
		if cached, ok := g.balances[item.Name]; ok && cached.result.Account != nil && cached.result.Account.Sign() > 0 {
			g.activeName = item.Name
			return item, true
		}
	}

	// 3. Fall back to the first non-exhausted profile in list order.
	for _, item := range p.Profiles {
		if !g.exhausted[strings.ToLower(item.Name)] {
			g.activeName = item.Name
			return item, true
		}
	}
	return profile{}, false
}

func (g *failoverGateway) markExhausted(name string) {
	g.mu.Lock()
	g.exhausted[strings.ToLower(name)] = true
	g.mu.Unlock()
}

func (g *failoverGateway) setActive(name string) {
	g.mu.Lock()
	g.activeName = name
	g.mu.Unlock()
}

func (g *failoverGateway) transportForProfile(item profile) *http.Transport {
	proxyURL, err := item.proxy()
	if err != nil || proxyURL == nil {
		return g.baseTransport
	}
	key := proxyURL.String()
	g.mu.Lock()
	defer g.mu.Unlock()
	if tr, ok := g.transports[key]; ok {
		return tr
	}
	tr := g.baseTransport.Clone()
	tr.Proxy = http.ProxyURL(proxyURL)
	g.transports[key] = tr
	return tr
}

func (g *failoverGateway) forward(ctx context.Context, incoming *http.Request, body []byte, item profile, apiKey string, authMode gatewayAuthMode) (*http.Response, error) {
	rawQuery := incoming.URL.RawQuery
	if authMode == authQueryKey {
		q := incoming.URL.Query()
		q.Set("key", apiKey)
		rawQuery = q.Encode()
	}
	target := &url.URL{
		Scheme:   g.upstream.Scheme,
		Host:     g.upstream.Host,
		Path:     incoming.URL.Path,
		RawPath:  incoming.URL.RawPath,
		RawQuery: rawQuery,
	}
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, incoming.Method, target.String(), reader)
	if err != nil {
		return nil, err
	}
	copyHeaders(req.Header, incoming.Header)
	for _, h := range hopByHopHeaders {
		req.Header.Del(h)
	}
	switch authMode {
	case authGoogHeader:
		req.Header.Set("x-goog-api-key", apiKey)
	case authQueryKey:
		req.Header.Del("x-goog-api-key")
		req.Header.Del("Authorization")
	default:
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	req.Host = g.upstream.Host
	if len(body) > 0 {
		req.ContentLength = int64(len(body))
	}
	client := &http.Client{
		Transport: g.transportForProfile(item),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return client.Do(req)
}

func inspectForFailover(resp *http.Response) (bool, []byte) {
	switch resp.StatusCode {
	case http.StatusPaymentRequired, http.StatusUnauthorized:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorInspectSize))
		return true, body
	case http.StatusBadRequest, http.StatusForbidden, http.StatusTooManyRequests, http.StatusInternalServerError:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorInspectSize))
		if isBalanceExhaustedBody(body) {
			return true, body
		}
		return false, body
	default:
		return false, nil
	}
}

func isBalanceExhaustedBody(body []byte) bool {
	lower := strings.ToLower(string(body))
	for _, marker := range balanceExhaustedMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func copyHeaders(dst, src http.Header) {
	for k, vals := range src {
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func streamResponse(w http.ResponseWriter, body io.Reader) {
	flusher, canFlush := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if canFlush {
				flusher.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}
