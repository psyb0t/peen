package telegram

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/psyb0t/aichteeteapee"
)

func New(token string) (*Client, error) {
	return newClient(token, apiBaseURL, &http.Client{})
}

// Endpoint injection is private and exists solely for loopback HTTP tests.
func newClient(token, endpoint string, client *http.Client) (*Client, error) {
	if !validToken(token) || client == nil || !validEndpoint(endpoint) {
		return nil, invalidInput()
	}

	copied := *client
	copied.Timeout = clientTimeout
	copied.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	return &Client{
		token: token, baseURL: strings.TrimRight(endpoint, "/"),
		http: &copied,
	}, nil
}

func validEndpoint(value string) bool {
	parsed, err := url.Parse(value)
	if err != nil {
		return false
	}

	return (parsed.Scheme == "http" || parsed.Scheme == "https") &&
		parsed.Host != "" && parsed.User == nil && parsed.RawQuery == "" &&
		parsed.Fragment == "" && (parsed.Path == "" || parsed.Path == "/")
}

func (c *Client) call(
	ctx context.Context, method string, body io.Reader,
	contentType string, timeout time.Duration,
) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	data, status, err := c.send(ctx, http.MethodPost,
		c.baseURL+"/bot"+c.token+"/"+method,
		body, contentType, maxJSONBytes)
	if err != nil {
		return nil, err
	}

	var response apiResponse

	decodeErr := json.Unmarshal(data, &response)

	// Telegram answers a failure with a JSON envelope under a non-200 status,
	// so the envelope is read first, and a status with no envelope still
	// reports its code.
	if status != http.StatusOK {
		return nil, apiFailure(response, status)
	}

	if decodeErr != nil {
		return nil, invalidResponse()
	}

	if !response.OK {
		return nil, apiFailure(response, status)
	}

	if len(response.Result) == 0 {
		return nil, requestFailure(ctx)
	}

	return response.Result, nil
}

// exchange is send for a response that must be a plain 200.
func (c *Client) exchange(
	ctx context.Context, method, endpoint string, body io.Reader,
	contentType string, maximum int64,
) ([]byte, error) {
	data, status, err := c.send(ctx, method, endpoint, body, contentType,
		maximum)
	if err != nil {
		return nil, err
	}

	if status != http.StatusOK {
		return nil, requestFailure(ctx)
	}

	return data, nil
}

// send does one request and returns the bounded body with the HTTP status.
func (c *Client) send(
	ctx context.Context, method, endpoint string, body io.Reader,
	contentType string, maximum int64,
) ([]byte, int, error) {
	request, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, 0, requestFailure(ctx)
	}

	if contentType != "" {
		request.Header.Set(aichteeteapee.HeaderNameContentType, contentType)
	}

	response, err := c.http.Do(request)
	if err != nil {
		return nil, 0, requestFailure(ctx)
	}

	data, readErr := io.ReadAll(io.LimitReader(response.Body, maximum+1))

	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		return nil, 0, requestFailure(ctx)
	}

	if int64(len(data)) > maximum {
		return nil, 0, sizeFailure()
	}

	return data, response.StatusCode, nil
}
