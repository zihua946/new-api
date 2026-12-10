package mcp

import (
	"context"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
)

// Validate and dial the same resolved IP. Proxy environment variables and
// redirects cannot move credentials outside the configured destination.
func httpClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: timeout,
		IdleConnTimeout: 60 * time.Second, MaxIdleConnsPerHost: 4, ForceAttemptHTTP2: true}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		number, err := strconv.Atoi(port)
		policy := &common.SSRFProtection{AllowPrivateIp: privateHost(host)}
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
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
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
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		return fail(502, "MCP authorization endpoint is unavailable.")
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, (128<<10)+1))
	if response.StatusCode != 200 && response.StatusCode != 201 {
		failure := &Failure{Status: response.StatusCode, Message: "MCP authorization request was rejected."}
		// Only an explicit OAuth error from an unsuccessful response can reject a
		// client. Never infer deletion from a bare HTTP status or error description.
		if err == nil && len(data) <= 128<<10 && (response.StatusCode == 400 || response.StatusCode == 401) {
			var body struct {
				Error string `json:"error"`
			}
			if common.Unmarshal(data, &body) == nil && body.Error == "invalid_client" {
				failure.oauthError = body.Error
			}
		}
		return failure
	}
	if err != nil || len(data) > 128<<10 || common.Unmarshal(data, result) != nil {
		return fail(502, "Invalid MCP authorization response.")
	}
	return nil
}
