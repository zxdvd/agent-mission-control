package cli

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
	"strconv"
	"strings"
	"syscall"
	"time"
)

const defaultServer = "http://127.0.0.1:8080"
const maxJSON = 16 << 20
const executionHeader = "X-PMC-Execution-Context"

type failure struct {
	Code              string `json:"code"`
	Message           string `json:"message"`
	exit              int
	body              []byte
	channelDiagnostic string
}

func invalid(code, message string) *failure {
	return &failure{Code: code, Message: message, exit: 2}
}

func failed(code, message string) *failure {
	return &failure{Code: code, Message: message, exit: 1}
}

func normalizeServer(value string) (string, error) {
	address, err := url.Parse(strings.TrimSpace(value))
	if err != nil || address.Hostname() == "" || (address.Scheme != "http" && address.Scheme != "https") ||
		address.User != nil || address.ForceQuery || address.RawQuery != "" || address.Fragment != "" {
		return "", fmt.Errorf("server address must be an absolute HTTP or HTTPS URL without credentials, a query, or a fragment")
	}
	host := strings.ToLower(address.Hostname())
	port := address.Port()
	if port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return "", fmt.Errorf("server address has an invalid port")
		}
		port = strconv.Itoa(number)
	}
	switch {
	case port != "" && !((address.Scheme == "http" && port == "80") || (address.Scheme == "https" && port == "443")):
		address.Host = net.JoinHostPort(host, port)
	case strings.Contains(host, ":"):
		address.Host = "[" + host + "]"
	default:
		address.Host = host
	}
	address.RawPath = strings.TrimRight(address.EscapedPath(), "/")
	address.Path, _ = url.PathUnescape(address.RawPath)
	return address.String(), nil
}

type client struct {
	base      string
	token     string
	execution string
}

func (c client) request(ctx context.Context, method, path string, query url.Values, input []byte) ([]byte, *failure) {
	location := c.base + "/api/v1" + path
	if len(query) > 0 {
		location += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, location, bytes.NewReader(input))
	if err != nil {
		return nil, failed("request_failed", "could not construct request: "+err.Error())
	}
	req.Header.Set("Accept", "application/json")
	if len(input) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.execution != "" {
		req.Header.Set(executionHeader, c.execution)
	}
	httpClient := http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	// Keep execution receipts in the calling process across a short service restart.
	// Retry only the TCP dial: once connected, the server may have committed the write.
	if c.execution != "" && method == http.MethodPost && (path == "/updates" || path == "/checkpoint") {
		if base, ok := http.DefaultTransport.(*http.Transport); ok && base.DialContext != nil {
			transport := base.Clone()
			deadline := time.Now().Add(httpClient.Timeout)
			transport.DialContext = func(dialCtx context.Context, network, address string) (net.Conn, error) {
				for {
					conn, err := base.DialContext(dialCtx, network, address)
					if !errors.Is(err, syscall.ECONNREFUSED) || time.Until(deadline) <= time.Second {
						return conn, err
					}
					select {
					case <-dialCtx.Done():
						return nil, dialCtx.Err()
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(time.Second):
					}
				}
			}
			httpClient.Transport = transport
			defer transport.CloseIdleConnections()
		}
	}
	res, err := httpClient.Do(req)
	if err != nil {
		problem := failed("connection_failed", "could not reach the PMC server: "+err.Error())
		problem.channelDiagnostic = executionChannelDiagnostic(c.execution, path, err)
		return nil, problem
	}
	defer res.Body.Close()

	body, err := io.ReadAll(io.LimitReader(res.Body, maxJSON+1))
	if err != nil {
		return nil, failed("response_failed", "could not read the PMC server response: "+err.Error())
	}
	if len(body) > maxJSON {
		return nil, failed("response_too_large", "the PMC server response exceeded 16 MiB")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var envelope struct{ Error *failure }
		if json.Unmarshal(body, &envelope) == nil && envelope.Error != nil && envelope.Error.Code != "" {
			envelope.Error.body = body
			envelope.Error.exit = 1
			return nil, envelope.Error
		}
		return nil, failed("server_error", "PMC server returned HTTP "+res.Status)
	}
	if res.StatusCode == http.StatusNoContent && len(body) == 0 {
		return []byte("{}"), nil
	}
	if !json.Valid(body) {
		return nil, failed("invalid_response", "PMC server returned invalid JSON")
	}
	return body, nil
}
