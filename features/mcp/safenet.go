package mcptools

import (
	"net/http"

	"github.com/7ar-chat/harness/adapters/safenet"
)

// SafeTransport is the transport for a server a user supplied (see adapters/safenet).
func SafeTransport() *http.Transport { return safenet.SafeTransport() }

// SafeCheckRedirect limits and checks the redirects a guarded request follows (see adapters/safenet).
func SafeCheckRedirect(req *http.Request, via []*http.Request) error {
	return safenet.SafeCheckRedirect(req, via)
}
