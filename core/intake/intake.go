// Package intake reads the open issues of the issue trackers that are not code hosts (Linear, Jira) for a project's
// intake list: the issues a person may hand to an agent with one click. The code hosts (GitHub, GitLab, Gitea) are
// read through requirements.IssueSource instead; this package holds only what those do not cover.
//
// A Provider is built per call from a project's configuration (app/product keeps it sealed with the server key). The
// clients never log or return a credential; an error carries the tracker's status, never its body.
package intake

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Issue is an open issue of a tracker.
type Issue struct {
	// Key is the tracker's human id ("ENG-123", "PROJ-7"), unique within the tracker.
	Key       string
	Title     string
	Body      string
	URL       string
	Author    string
	Labels    []string
	CreatedAt time.Time
}

// Provider lists the open issues of one configured tracker.
type Provider interface {
	// Source is the requirements.Origin kind the issues get (requirements.SourceLinearIssue, SourceJiraIssue).
	Source() string
	// Scope is the Origin.Repo of the issues: the workspace or site the keys are unique in.
	Scope() string
	// Check verifies the credentials with one cheap call.
	Check(ctx context.Context) error
	// OpenIssues lists at most max open issues, newest first.
	OpenIssues(ctx context.Context, max int) ([]Issue, error)
}

// Errors of the providers.
var (
	// ErrAuth is the tracker refusing the credentials (401, 403).
	ErrAuth = errors.New("intake: the tracker refused the credentials")
)

// MaxBody caps the text kept of an issue's description.
const MaxBody = 20000

// StatusError is a tracker's answer other than success; the body is not kept (it may echo a credential).
type StatusError struct {
	Tracker string
	Status  int
}

func (e *StatusError) Error() string { return fmt.Sprintf("%s: status %d", e.Tracker, e.Status) }

// do sends req and decodes nothing: it returns the body of a 2xx, ErrAuth on 401/403, a StatusError otherwise (with
// the body, for a caller that reads the tracker's error code; the error itself never carries it).
func do(hc *http.Client, req *http.Request, tracker string) ([]byte, error) {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", tracker, scrubURL(err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", tracker, err)
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, ErrAuth
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return body, &StatusError{tracker, resp.StatusCode}
	}
	return body, nil
}

// scrubURL drops the URL of a transport error (it may carry a query the caller typed); the cause stays.
func scrubURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func clip(s string) string {
	if len(s) <= MaxBody {
		return s
	}
	cut := MaxBody
	for cut > 0 && (s[cut]&0xC0) == 0x80 { // do not split a UTF-8 sequence
		cut--
	}
	return s[:cut] + "\n\n[truncated]"
}
