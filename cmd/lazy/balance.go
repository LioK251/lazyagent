package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const agentRouterOrigin = "https://agentrouter.org"
const balanceTimeout = 8 * time.Second

type balanceClient struct {
	http  *http.Client
	slots chan struct{}
}

type balanceResult struct {
	Name              string
	Available         *big.Rat
	Unlimited         bool
	Account           *big.Rat
	OK                bool
	Problem           string
	Legacy            bool
	AccountConfigured bool
	AccountProblem    string
}

type balanceError struct {
	status int
	reason string
}

func (e *balanceError) Error() string { return "Unavailable: " + e.reason }

func (r balanceResult) keyQuota(unit *big.Rat) string {
	if r.Unlimited {
		return "No key limit"
	}
	return formatQuota(r.Available, unit)
}

func (r balanceResult) profileLabel(unit *big.Rat) string {
	if r.Account != nil {
		return r.Name + " * " + formatQuota(r.Account, unit)
	}
	return r.Name + " * set up balance"
}

func (r balanceResult) summary(unit *big.Rat) string {
	account := formatQuota(r.Account, unit)
	if r.Account == nil {
		account = "account setup needed"
		if r.AccountConfigured {
			account = "account unavailable"
		}
	}
	key := r.keyQuota(unit)
	if !r.OK {
		key = "key unavailable"
	}
	return account + " · " + key
}

func (r balanceResult) details(unit *big.Rat) string {
	key := r.keyQuota(unit)
	if !r.OK {
		key = "Unavailable: " + r.Problem
	}
	text := "Key quota: " + key + "\nAccount balance: " + formatQuota(r.Account, unit)
	if r.Account == nil && r.AccountConfigured {
		text += "\nUnavailable: " + r.AccountProblem
	}
	if r.Account == nil && !r.AccountConfigured {
		text += "\nSet up account balance in the menu or run lazy account <name>."
	}
	return text
}

type apiEnvelope struct {
	Success *bool           `json:"success"`
	Code    *bool           `json:"code"`
	Data    json.RawMessage `json:"data"`
}

func newBalanceClient() *balanceClient {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxConnsPerHost = 3
	return &balanceClient{
		http: &http.Client{
			Timeout:   balanceTimeout,
			Transport: transport,
			// Never forward credentials through a redirect, including subdomains.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		slots: make(chan struct{}, 3),
	}
}

func (c *balanceClient) request(ctx context.Context, path, key string, userID int64) ([]byte, error) {
	return c.requestAPI(ctx, http.MethodGet, path, key, userID, nil)
}

func (c *balanceClient) requestAPI(ctx context.Context, method, path, key string, userID int64, payload []byte) ([]byte, error) {
	read := method == http.MethodGet && (path == "/api/status" || path == "/api/pricing" || path == "/api/usage/token/" || path == "/v1/dashboard/billing/subscription" || path == "/api/user/self") && payload == nil
	login := method == http.MethodPost && path == "/api/user/login" && key == "" && userID == 0
	if !read && !login {
		return nil, &balanceError{reason: "unsupported endpoint"}
	}
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return nil, &balanceError{reason: "request canceled or timed out"}
	}
	req, err := http.NewRequestWithContext(ctx, method, agentRouterOrigin+path, bytes.NewReader(payload))
	if err != nil {
		return nil, &balanceError{reason: "invalid request"}
	}
	req.Header.Set("Accept", "application/json")
	if login {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if userID > 0 {
		req.Header.Set("New-Api-User", strconv.FormatInt(userID, 10))
	}
	client := c.http
	if login {
		// Bonus collection requires a fresh login, not a previously issued session.
		fresh := *client
		fresh.Jar = nil
		client = &fresh
	}
	response, err := client.Do(req)
	if err != nil {
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return nil, &balanceError{reason: "request timed out"}
		}
		return nil, &balanceError{reason: "network or TLS error"}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 {
		return nil, &balanceError{reason: "incomplete or oversized response"}
	}
	if strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "html") || bytes.HasPrefix(bytes.TrimSpace(body), []byte("<")) {
		return nil, &balanceError{reason: "provider returned a protection page"}
	}
	if response.StatusCode != http.StatusOK {
		reason := fmt.Sprintf("provider returned HTTP %d", response.StatusCode)
		if response.StatusCode == 401 || response.StatusCode == 403 {
			reason = fmt.Sprintf("access denied (HTTP %d)", response.StatusCode)
		}
		if response.StatusCode == 404 {
			reason = "balance endpoint not available (HTTP 404)"
			if login {
				reason = "login endpoint not available (HTTP 404)"
			}
		}
		return nil, &balanceError{status: response.StatusCode, reason: reason}
	}
	return body, nil
}

func (c *balanceClient) get(ctx context.Context, path, key string, result any) error {
	body, err := c.request(ctx, path, key, 0)
	if err != nil {
		return err
	}
	return decodeAPI(body, result)
}

func decodeAPI(body []byte, result any) error {
	var envelope apiEnvelope
	if json.Unmarshal(body, &envelope) != nil {
		return &balanceError{reason: "unexpected provider response"}
	}
	if (envelope.Success != nil && !*envelope.Success) || (envelope.Code != nil && !*envelope.Code) {
		return &balanceError{reason: "provider rejected the balance request"}
	}
	if (envelope.Success == nil && envelope.Code == nil) ||
		len(envelope.Data) == 0 || bytes.Equal(envelope.Data, []byte("null")) ||
		json.Unmarshal(envelope.Data, result) != nil {
		return &balanceError{reason: "unexpected provider response"}
	}
	return nil
}

func parseQuota(number *json.Number) *big.Rat {
	if number == nil || len(number.String()) > 64 {
		return nil
	}
	s := number.String()
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		exponent, err := strconv.Atoi(s[i+1:])
		if err != nil || exponent < -18 || exponent > 18 {
			return nil
		}
	}
	value, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil
	}
	return value
}

func (c *balanceClient) quotaPerUnit(ctx context.Context) *big.Rat {
	var data struct {
		QuotaPerUnit *json.Number `json:"quota_per_unit"`
	}
	if c.get(ctx, "/api/status", "", &data) != nil {
		return nil
	}
	value := parseQuota(data.QuotaPerUnit)
	if value == nil || value.Sign() <= 0 {
		return nil
	}
	return value
}

func (c *balanceClient) usage(ctx context.Context, item profile) balanceResult {
	scoped, err := c.withProfileProxy(item)
	if err != nil {
		return balanceResult{Name: item.Name, Problem: err.Error()}
	}
	if scoped != c {
		defer scoped.http.CloseIdleConnections()
	}
	c = scoped
	ctx, cancel := context.WithTimeout(ctx, balanceTimeout)
	defer cancel()
	type accountResult struct {
		quota *big.Rat
		err   error
	}
	var account chan accountResult
	if item.ConsoleToken != "" {
		account = make(chan accountResult, 1)
		go func() {
			quota, err := c.accountQuota(ctx, item)
			account <- accountResult{quota, err}
		}()
	}
	result := c.keyUsage(ctx, item)
	if account != nil {
		reply := <-account
		result.AccountConfigured = true
		if reply.err == nil {
			result.Account = reply.quota
		} else {
			result.AccountProblem = reply.err.Error()
			var failure *balanceError
			if errors.As(reply.err, &failure) {
				result.AccountProblem = failure.reason
			}
		}
	}
	return result
}

func (c *balanceClient) accountQuota(ctx context.Context, item profile) (*big.Rat, error) {
	token, err := decryptKey(item.ConsoleToken)
	if err != nil {
		return nil, errors.New("console token cannot be decrypted")
	}
	defer clear(token)
	body, err := c.request(ctx, "/api/user/self", string(token), item.ConsoleUserID)
	if err != nil {
		return nil, err
	}
	var data struct {
		Quota *json.Number `json:"quota"`
	}
	if decodeAPI(body, &data) != nil {
		return nil, errors.New("console credentials rejected; check the system access token and user ID")
	}
	quota := parseQuota(data.Quota)
	if quota == nil {
		return nil, errors.New("account quota is missing from the response")
	}
	return quota, nil
}

func (c *balanceClient) keyUsage(ctx context.Context, item profile) balanceResult {
	result := balanceResult{Name: item.Name, Problem: "unexpected provider response"}
	key, err := item.decrypt()
	if err != nil {
		result.Problem = "key cannot be decrypted"
		return result
	}
	defer clear(key)
	var data struct {
		Available *json.Number `json:"total_available"`
		Unlimited *bool        `json:"unlimited_quota"`
		UserQuota *struct {
			Available *json.Number `json:"total_available"`
		} `json:"user_quota"`
	}
	if err := c.get(ctx, "/api/usage/token/", string(key), &data); err != nil {
		var failure *balanceError
		if errors.As(err, &failure) {
			result.Problem = failure.reason
			if failure.status == http.StatusNotFound {
				return c.legacyUsage(ctx, string(key), result)
			}
		}
		return result
	}
	if data.Unlimited == nil {
		return result
	}
	result.Available = parseQuota(data.Available)
	result.Unlimited = *data.Unlimited
	if !result.Unlimited && result.Available == nil {
		return result
	}
	if data.UserQuota != nil {
		result.Account = parseQuota(data.UserQuota.Available)
	}
	result.OK = true
	return result
}

func (c *balanceClient) legacyUsage(ctx context.Context, key string, result balanceResult) balanceResult {
	body, err := c.request(ctx, "/v1/dashboard/billing/subscription", key, 0)
	if err != nil {
		var failure *balanceError
		if errors.As(err, &failure) {
			result.Problem = failure.reason
		}
		return result
	}
	var data struct {
		Object string       `json:"object"`
		Hard   *json.Number `json:"hard_limit_usd"`
		Soft   *json.Number `json:"soft_limit_usd"`
		System *json.Number `json:"system_hard_limit_usd"`
	}
	if json.Unmarshal(body, &data) != nil || data.Object != "billing_subscription" {
		return result
	}
	// shortcut: finite legacy credit has unknown account/key scope; require the token-usage API before labelling it a balance.
	for _, number := range []*json.Number{data.Hard, data.Soft, data.System} {
		value := parseQuota(number)
		if value == nil || value.Cmp(big.NewRat(100000000, 1)) != 0 {
			result.Problem = "provider does not expose separate key/account balances"
			return result
		}
	}
	result.OK, result.Unlimited, result.Legacy = true, true, true
	return result
}

func (c *balanceClient) check(ctx context.Context, items []profile) ([]balanceResult, *big.Rat) {
	results := make([]balanceResult, len(items))
	var unit *big.Rat
	var wg sync.WaitGroup
	wg.Go(func() {
		for _, item := range items {
			scoped, err := c.withProfileProxy(item)
			if err != nil {
				continue
			}
			unit = scoped.quotaPerUnit(ctx)
			if scoped != c {
				scoped.http.CloseIdleConnections()
			}
			if unit != nil || ctx.Err() != nil {
				return
			}
		}
		if len(items) == 0 || items[0].ProxyURL != "" {
			unit = c.quotaPerUnit(ctx)
		}
	})
	jobs := make(chan int)
	for range min(3, len(items)) {
		wg.Go(func() {
			for i := range jobs {
				results[i] = c.usage(ctx, items[i])
			}
		})
	}
	for i := range items {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	c.http.CloseIdleConnections()
	return results, unit
}

func formatQuota(value, unit *big.Rat) string {
	if value == nil {
		return "not reported"
	}
	if unit == nil {
		if value.IsInt() {
			return value.Num().String() + " quota units"
		}
		return decimal(value) + " quota units"
	}
	return decimal(new(big.Rat).Quo(value, unit)) + " USD"
}

func decimal(value *big.Rat) string {
	if value.Sign() != 0 && new(big.Rat).Abs(value).Cmp(big.NewRat(1, 1000000)) < 0 {
		if value.Sign() < 0 {
			return "> -0.000001"
		}
		return "< 0.000001"
	}
	s := value.FloatString(6)
	for strings.HasSuffix(s, "0") && len(s)-strings.IndexByte(s, '.') > 3 {
		s = strings.TrimSuffix(s, "0")
	}
	return s
}
