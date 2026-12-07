package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/server"
)

const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`

// An MCP server on loopback, as the services run in mini, answers clients that
// reach mini by any name: through the gateway on localhost, from another
// machine, or from the sandbox through sandbox-gate.
func TestMCPServersAnswerClientsThatReachMiniByAnotherName(t *testing.T) {
	const path = "/api/agent-retrieval/v1/mcp/"
	upstream := httptest.NewServer(server.NewStreamableHTTPServer(
		server.NewMCPServer("test", "1"), server.WithEndpointPath(path)))
	defer upstream.Close()
	gateway := forward(strings.TrimPrefix(upstream.URL, "http://"))

	for _, host := range []string{"127.0.0.1:8000", "localhost:8000", "mini.example:8000", "192.168.1.20:8000", "sandbox-gate:18000"} {
		req := httptest.NewRequest(http.MethodPost, "http://"+host+path, strings.NewReader(initialize))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		rec := httptest.NewRecorder()
		gateway.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("Host %s: %d %s", host, rec.Code, strings.TrimSpace(rec.Body.String()))
		}
	}
}

// An MCP endpoint learns the address the client used from X-Forwarded-Host,
// and keeps the one a proxy in front of mini set. Everything else goes on with
// the Host it came with.
func TestOnlyMCPEndpointsGetTheUpstreamAsHost(t *testing.T) {
	type seen struct{ host, forwarded string }
	got := make(chan seen, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got <- seen{r.Host, r.Header.Get("X-Forwarded-Host")}
	}))
	defer upstream.Close()
	address := strings.TrimPrefix(upstream.URL, "http://")
	gateway := forward(address)

	for _, c := range []struct {
		path, forwarded string
		want            seen
	}{
		{"/api/agent-retrieval/v1/mcp/", "", seen{address, "mini.example:8000"}},
		{"/api/workshop/v1/mcp", "", seen{address, "mini.example:8000"}},
		{"/api/agent-retrieval/v1/mcp/", "bkn.example.com", seen{address, "bkn.example.com"}},
		{"/api/agent-retrieval/v1/kn/search", "", seen{"mini.example:8000", ""}},
		{"/api/workshop/v1/mcpish", "", seen{"mini.example:8000", ""}},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://mini.example:8000"+c.path, nil)
		if c.forwarded != "" {
			req.Header.Set("X-Forwarded-Host", c.forwarded)
		}
		gateway.ServeHTTP(httptest.NewRecorder(), req)
		if s := <-got; s != c.want {
			t.Errorf("%s (X-Forwarded-Host %q): upstream saw Host %q, X-Forwarded-Host %q; want %q, %q",
				c.path, c.forwarded, s.host, s.forwarded, c.want.host, c.want.forwarded)
		}
	}
}
