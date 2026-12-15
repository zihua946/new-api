package mcp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/samber/hot/pkg/base"
	"github.com/samber/hot/pkg/lru"
)

type clientPolicy struct {
	timeout      time.Duration
	privateHosts string
	maxConns     int
}

// Transports pool connections per origin. Bound the number of distinct
// timeout policies and never share cookies, authorization or session headers.
var (
	clientsMu sync.Mutex
	clients   = lru.NewLRUCacheWithEvictionCallback(16, func(_ base.EvictionReason, _ clientPolicy, client *http.Client) {
		client.CloseIdleConnections()
	})
)

// Validate and dial the same resolved IP. Proxy environment variables and
// redirects cannot move credentials outside the configured destination.
func httpClient(timeout time.Duration) *http.Client {
	key := clientPolicy{timeout: timeout, privateHosts: os.Getenv("MCP_ALLOWED_PRIVATE_HOSTS"),
		maxConns: max(1, common.GetEnvOrDefault("MCP_MAX_CONNECTIONS_PER_HOST", 256))}
	clientsMu.Lock()
	defer clientsMu.Unlock()
	if client, ok := clients.Get(key); ok {
		return client
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: timeout,
		IdleConnTimeout: 60 * time.Second, MaxIdleConns: 32, MaxIdleConnsPerHost: 4, MaxConnsPerHost: key.maxConns, ForceAttemptHTTP2: true}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		number, err := strconv.Atoi(port)
		policy := &common.SSRFProtection{AllowPrivateIp: privateHost(host, key.privateHosts)}
		if err != nil || policy.ValidateNetworkTarget(host, number) != nil {
			return nil, fail(502, "MCP network destination is blocked.")
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil || len(ips) == 0 {
			return nil, fail(502, "MCP network destination is unavailable.")
		}
		for _, ip := range ips {
			if policy.ValidateResolvedIP(host, ip.IP) != nil {
				return nil, fail(502, "MCP network destination is blocked.")
			}
		}
		for _, ip := range ips {
			var connection net.Conn
			connection, err = dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
			if err == nil {
				return connection, nil
			}
		}
		return nil, err
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	clients.Set(key, client)
	return client
}

func upstreamRequestError(err error, message string) error {
	var networkError net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &networkError) && networkError.Timeout() {
		return fail(http.StatusGatewayTimeout, "MCP upstream request timed out.")
	}
	return fail(http.StatusBadGateway, message)
}

// A busy or unavailable upstream cannot tell us whether OAuth is required.
// Keep its retry advice without forwarding arbitrary headers or error text.
func upstreamFailure(response *http.Response) *Failure {
	status := response.StatusCode
	if status != http.StatusTooManyRequests && status < 500 {
		return nil
	}
	failure := &Failure{Status: status, Message: "MCP upstream request failed."}
	if status == http.StatusTooManyRequests {
		failure.Message = "Too many requests"
	} else if status == http.StatusGatewayTimeout {
		failure.Message = "MCP upstream request timed out."
	}
	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
		value := response.Header.Get("Retry-After")
		seconds, err := strconv.Atoi(value)
		if err != nil {
			seconds = 0
			if until, err := http.ParseTime(value); err == nil {
				seconds = int(time.Until(until)/time.Second) + 1
			}
		}
		failure.RetryAfter = min(3600, max(0, seconds))
	}
	return failure
}

func requestJSON(ctx context.Context, method, target string, body io.Reader, headers http.Header, result any) error {
	if _, err := endpoint(target); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return err
	}
	request.Header = headers.Clone()
	if request.Header == nil {
		request.Header = make(http.Header)
	}
	request.Header.Set("Accept", "application/json")
	client := httpClient(15 * time.Second)
	response, err := client.Do(request)
	if err != nil {
		return upstreamRequestError(err, "MCP authorization endpoint is unavailable.")
	}
	defer response.Body.Close()
	if failure := upstreamFailure(response); failure != nil {
		return failure
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, (128<<10)+1))
	if response.StatusCode != 200 && response.StatusCode != 201 {
		failure := &Failure{Status: response.StatusCode, Message: "MCP authorization request was rejected."}
		// Only explicit OAuth errors can invalidate a client or a grant.
		// Never retain upstream descriptions, arbitrary strings or credentials.
		if err == nil && len(data) <= 128<<10 && (response.StatusCode == 400 || response.StatusCode == 401) {
			var body struct {
				Error string `json:"error"`
			}
			if common.Unmarshal(data, &body) == nil {
				switch body.Error {
				case "invalid_client", "invalid_grant", "invalid_scope", "invalid_request":
					failure.oauthError = body.Error
				}
			}
		}
		return failure
	}
	if err != nil {
		return upstreamRequestError(err, "MCP authorization endpoint is unavailable.")
	}
	if len(data) > 128<<10 || common.Unmarshal(data, result) != nil {
		return fail(502, "Invalid MCP authorization response.")
	}
	return nil
}
