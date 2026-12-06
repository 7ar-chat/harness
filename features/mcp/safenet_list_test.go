package mcptools

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/7ar-chat/harness/config"
)

func cfgFor(url string) config.MCPServer { return config.MCPServer{Name: "x", URL: url} }

func TestListToolsReportsRejectedCredentialsAndHidesTheBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad key sk-secret-body", http.StatusUnauthorized)
	}))
	defer srv.Close()

	_, err := listTools(context.Background(), cfgFor(srv.URL), "t", 5e9, http.DefaultTransport)

	if !errors.Is(err, ErrRejected) {
		t.Fatalf("error %v", err)
	}
	if strings.Contains(err.Error(), "sk-secret-body") {
		t.Fatalf("the response body leaked: %v", err)
	}
}
