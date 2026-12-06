package product

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/7ar-chat/harness/app/product/mcpserver"
	"github.com/7ar-chat/harness/core/apitoken"
	"github.com/7ar-chat/harness/core/store"
	"github.com/7ar-chat/harness/core/work"
)

// The MCP server and the personal access tokens that authenticate it (see app/product/mcpserver and docs/mcp.md).
//
//	GET    /api/me/tokens       → {tokens: [AccessToken], mcpUrl}   the caller's tokens, newest first (revoked ones too)
//	POST   /api/me/tokens {name, expiresInDays?} → 201 CreatedAccessToken   the secret is in this answer only
//	DELETE /api/me/tokens/{id}  → 204   revokes the token: it stops authenticating at once
//	*      /mcp                 the MCP endpoint (Streamable HTTP), Authorization: Bearer <token> only
//
// The token routes are authenticated like the rest of the API (the browser session); a token does not authenticate
// them, so a leaked token cannot mint more. /mcp accepts only a token: the session cookie does not authenticate it.

// mcpPath is where the MCP endpoint is mounted.
const mcpPath = "/mcp"

const (
	maxTokensPerUser = 50
	maxTokenName     = 80
	maxTokenDays     = 366
)

// AccessToken is a personal access token as its owner sees it: never the secret.
type AccessToken struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Hint       string     `json:"hint"` // the first characters of the secret
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	RevokedAt  *time.Time `json:"revokedAt,omitempty"`
	// Active is false once the token is revoked or expired.
	Active bool `json:"active"`
}

// AccessTokenList answers GET /api/me/tokens.
type AccessTokenList struct {
	Tokens []AccessToken `json:"tokens"`
	// MCPURL is the address to give an MCP client ("" when MCP is not served).
	MCPURL string `json:"mcpUrl"`
}

// CreatedAccessToken answers POST /api/me/tokens: the token and, this once, its secret.
type CreatedAccessToken struct {
	AccessToken
	Token string `json:"token"`
}

func accessTokenView(t apitoken.Token, now time.Time) AccessToken {
	return AccessToken{ID: t.ID, Name: t.Name, Hint: t.Hint, CreatedAt: t.CreatedAt, LastUsedAt: t.LastUsedAt, ExpiresAt: t.ExpiresAt,
		RevokedAt: t.RevokedAt, Active: t.Active(now)}
}

// workService is the work API the MCP server runs on (s.work, set by New; a test may give its own).
func (s *server) workService() work.Service {
	if s.opt.workOverride != nil {
		return s.opt.workOverride
	}
	return s.work
}

// routeMCP serves the token routes and mounts the MCP endpoint (team mode with Options.Tokens).
func (s *server) routeMCP() {
	if s.opt.Tokens == nil {
		return
	}
	s.Route("GET /me/tokens", s.listTokens)
	s.Route("POST /me/tokens", s.createToken)
	s.Route("DELETE /me/tokens/{id}", s.revokeToken)
	svc := s.workService()
	if svc == nil {
		slog.Warn("mcp: no work service, /mcp is not served")
		return
	}
	s.Mux.Handle(mcpPath, mcpserver.NewHandler(mcpserver.Options{
		Deps:    mcpserver.Deps{Work: svc, Projects: mcpserver.ProjectsFunc(s.mcpProjects)},
		Tokens:  s.opt.Tokens,
		Allowed: s.mcpAllowed,
	}))
}

// mcpServed reports whether /mcp is mounted.
func (s *server) mcpServed() bool { return s.opt.Tokens != nil && s.workService() != nil }

// mcpAllowed reports whether login's account may use the product (the sign-up gate of the web API).
func (s *server) mcpAllowed(ctx context.Context, login string) (bool, error) {
	st, err := s.status(ctx, login)
	if err != nil {
		return false, err
	}
	return st != store.UserPending && st != store.UserRejected, nil
}

// mcpProjects lists login's projects for the list_projects tool.
func (s *server) mcpProjects(ctx context.Context, login string) ([]mcpserver.Project, error) {
	ps, err := s.team.ListProjects(ctx, login)
	if err != nil {
		return nil, err
	}
	base := s.configuredBase()
	out := make([]mcpserver.Project, 0, len(ps))
	for _, p := range ps {
		mp := mcpserver.Project{ID: p.ID, Name: p.Name, Role: p.Role, Description: p.Description}
		if base != "" {
			mp.URL = base + "/#/p/" + p.ID
		}
		out = append(out, mp)
	}
	return out, nil
}

func (s *server) listTokens(w http.ResponseWriter, r *http.Request, c Caller) {
	ts, err := s.opt.Tokens.List(r.Context(), c.Actor)
	if err != nil {
		fail(w, err)
		return
	}
	now := time.Now()
	out := AccessTokenList{Tokens: make([]AccessToken, 0, len(ts))}
	for _, t := range ts {
		out.Tokens = append(out.Tokens, accessTokenView(t, now))
	}
	if s.mcpServed() {
		out.MCPURL = s.publicBase(r) + mcpPath
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

func (s *server) createToken(w http.ResponseWriter, r *http.Request, c Caller) {
	var body struct {
		Name string `json:"name"`
		// ExpiresInDays is the token's lifetime; 0 or absent: it does not expire.
		ExpiresInDays int `json:"expiresInDays"`
	}
	if !decode(w, r, &body) {
		return
	}
	name := strings.TrimSpace(body.Name)
	switch {
	case name == "":
		writeError(w, http.StatusBadRequest, "invalid_request", "Name the token (for example the client it is for).")
		return
	case len([]rune(name)) > maxTokenName:
		writeError(w, http.StatusBadRequest, "invalid_request", "The name is too long (80 characters at most).")
		return
	case body.ExpiresInDays < 0 || body.ExpiresInDays > maxTokenDays:
		writeError(w, http.StatusBadRequest, "invalid_request", "A token expires within a year at most (expiresInDays 1 to 366, or 0 for never).")
		return
	}
	existing, err := s.opt.Tokens.List(r.Context(), c.Actor)
	if err != nil {
		fail(w, err)
		return
	}
	now := time.Now().UTC()
	active := 0
	for _, t := range existing {
		if t.Active(now) {
			active++
		}
	}
	if active >= maxTokensPerUser {
		writeError(w, http.StatusConflict, "too_many_tokens", "You have 50 active tokens: revoke one first.")
		return
	}
	secret, t, err := apitoken.New()
	if err != nil {
		fail(w, err)
		return
	}
	t.Login, t.Name, t.CreatedAt = c.Actor, name, now.Truncate(time.Microsecond)
	if body.ExpiresInDays > 0 {
		exp := t.CreatedAt.Add(time.Duration(body.ExpiresInDays) * 24 * time.Hour)
		t.ExpiresAt = &exp
	}
	if err := s.opt.Tokens.Create(r.Context(), t); err != nil {
		fail(w, err)
		return
	}
	slog.Info("access token created", "login", c.Actor, "token_id", t.ID, "token_name", t.Name)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, CreatedAccessToken{AccessToken: accessTokenView(t, now), Token: secret})
}

func (s *server) revokeToken(w http.ResponseWriter, r *http.Request, c Caller) {
	id := r.PathValue("id")
	err := s.opt.Tokens.Revoke(r.Context(), c.Actor, id, time.Now().UTC())
	if errors.Is(err, apitoken.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "No such token.")
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	slog.Info("access token revoked", "login", c.Actor, "token_id", id)
	w.WriteHeader(http.StatusNoContent)
}
