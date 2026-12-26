package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
)

// NewHTTPCommandTransport returns a transport for a JSON-RPC HTTP relay.
func NewHTTPCommandTransport(endpoint string) (pipeline.CommandTransport, error) {
	return NewHTTPCommandTransportWithRequestHook(endpoint, nil)
}

// NewHTTPCommandTransportWithRequestHook lets the caller apply credentials to relay requests.
func NewHTTPCommandTransportWithRequestHook(endpoint string, prepareRequest func(*http.Request) error) (pipeline.CommandTransport, error) {
	return NewHTTPCommandTransportWithClient(endpoint, nil, prepareRequest)
}

// NewHTTPCommandTransportWithClient accepts the configured relay HTTP client.
func NewHTTPCommandTransportWithClient(endpoint string, client *http.Client, prepareRequest func(*http.Request) error) (pipeline.CommandTransport, error) {
	uri, err := url.Parse(endpoint)
	if err != nil || (uri.Scheme != "http" && uri.Scheme != "https") || uri.Hostname() == "" || uri.User != nil || uri.Fragment != "" {
		return nil, fmt.Errorf("command relay endpoint must be an absolute HTTP or HTTPS URL")
	}
	if client == nil {
		client = http.DefaultClient
	}
	relayClient := *client
	relayClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &httpCommandTransport{
		endpoint:       uri.String(),
		prepareRequest: prepareRequest,
		client:         &relayClient,
	}, nil
}

type httpCommandTransport struct {
	endpoint       string
	client         *http.Client
	prepareRequest func(*http.Request) error
}

func (t *httpCommandTransport) Send(ctx context.Context, req pipeline.CommandRequest) (pipeline.CommandResponse, error) {
	var result pipeline.CommandResponse
	body, err := json.Marshal(req)
	if err != nil {
		return result, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint, bytes.NewReader(body))
	if err != nil {
		return result, err
	}
	request.Header.Set("Content-Type", "application/json")
	if t.prepareRequest != nil {
		if err := t.prepareRequest(request); err != nil {
			return result, err
		}
	}
	resp, err := t.client.Do(request)
	if err != nil {
		return result, err
	}
	defer resp.Body.Close()

	// Allow for JSON escaping of both bounded inline streams.
	const maxResponseBytes = 16 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return result, err
	}
	if len(data) > maxResponseBytes {
		return result, fmt.Errorf("command relay response exceeds %d bytes", maxResponseBytes)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&result); err != nil {
		return result, fmt.Errorf("decode command relay response (HTTP %d): %w", resp.StatusCode, err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return result, fmt.Errorf("command relay response contains trailing data")
	}
	if (resp.StatusCode < 200 || resp.StatusCode >= 300) && result.Error == nil {
		return result, fmt.Errorf("command relay returned HTTP %d", resp.StatusCode)
	}
	return result, nil
}
