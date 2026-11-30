package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var githubRepoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9_.-]{1,100}$`)
var githubRequestIDPattern = regexp.MustCompile(`^[A-Za-z0-9:-]{1,128}$`)
var githubSecretPattern = regexp.MustCompile(`(ghp_|github_pat_)[A-Za-z0-9_]{16,}`)

func githubRepoParts(repo string) (string, string, error) {
	if !githubRepoPattern.MatchString(repo) {
		return "", "", githubFailure("invalid_argument", "repository must be owner/repo")
	}
	owner, name, _ := strings.Cut(repo, "/")
	if name == "." || name == ".." {
		return "", "", githubFailure("invalid_argument", "invalid repository")
	}
	return owner, name, nil
}
func (c GitHubProjectConfig) validateRepositories() error {
	if len(c.Repositories) > 100 {
		return errors.New("too many github_projects.repositories")
	}
	seen := map[string]bool{}
	for _, repo := range c.Repositories {
		owner, _, err := githubRepoParts(repo)
		if err != nil {
			return err
		}
		found := false
		for _, o := range c.Organizations {
			if strings.EqualFold(o, owner) {
				found = true
				break
			}
		}
		if !found || seen[strings.ToLower(repo)] {
			return errors.New("invalid or duplicate github_projects.repositories entry")
		}
		seen[strings.ToLower(repo)] = true
	}
	return nil
}
func (c GitHubProjectConfig) authorizeRepository(repo string, write bool) error {
	owner, _, err := githubRepoParts(repo)
	if err != nil {
		return err
	}
	if err = c.authorize(owner, write); err != nil {
		return githubFailure("permission_denied", err.Error())
	}
	for _, allowed := range c.Repositories {
		if strings.EqualFold(allowed, repo) {
			return nil
		}
	}
	return githubFailure("permission_denied", "GitHub repository not allowed")
}

// Error details accompany the existing MCP error string; existing tools retain
// their response contract. Never include untrusted HTTP bodies in errors.
type GitHubAPIError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
	Operation string `json:"operation,omitempty"`
	RequestID string `json:"request_id,omitempty"`
	Outcome   string `json:"outcome"`
	Status    int    `json:"http_status,omitempty"`
}

func (e *GitHubAPIError) Error() string { return e.Message }
func githubFailure(code, msg string) *GitHubAPIError {
	return &GitHubAPIError{Code: code, Message: msg, Outcome: "confirmed_failure"}
}
func githubErrorDetails(err error, op string) *GitHubAPIError {
	if err == nil {
		return nil
	}
	var e *GitHubAPIError
	if errors.As(err, &e) {
		copy := *e
		if copy.Operation == "" {
			copy.Operation = op
		}
		return &copy
	}
	return &GitHubAPIError{Code: "operation_failed", Message: githubSecretPattern.ReplaceAllString(err.Error(), "[redacted]"), Operation: op, Outcome: "confirmed_failure"}
}
func githubHTTPFailure(res *http.Response, write bool) *GitHubAPIError {
	e := githubFailure("api_error", fmt.Sprintf("GitHub API HTTP %d", res.StatusCode))
	e.Status = res.StatusCode
	if v := res.Header.Get("X-GitHub-Request-Id"); githubRequestIDPattern.MatchString(v) && !githubSecretPattern.MatchString(v) {
		e.RequestID = v
	}
	switch res.StatusCode {
	case 401:
		e.Code = "authentication_failed"
	case 403:
		e.Code = "permission_denied"
		if res.Header.Get("X-RateLimit-Remaining") == "0" || res.Header.Get("Retry-After") != "" {
			e.Code = "rate_limited"
			e.Retryable = !write
		}
	case 404:
		e.Code = "not_found_or_inaccessible"
	case 409:
		e.Code = "conflict"
	case 422:
		e.Code = "validation_failed"
	case 429:
		e.Code = "rate_limited"
		e.Retryable = !write
	case 408, 500, 502, 503, 504:
		e.Code = "transient_failure"
		e.Retryable = !write
	}
	if write && (res.StatusCode >= 500 || res.StatusCode == 408) {
		e.Outcome = "uncertain"
		e.Retryable = false
	}
	return e
}
func githubTransportFailure(write bool, code string) *GitHubAPIError {
	e := githubFailure(code, "GitHub request failed; inspect resource state before retrying a mutation")
	e.Retryable = !write
	if write {
		e.Outcome = "uncertain"
	}
	return e
}
func githubRedact(raw []byte, token string) []byte {
	if token != "" {
		raw = bytes.ReplaceAll(raw, []byte(token), []byte("[redacted]"))
	}
	return githubSecretPattern.ReplaceAll(raw, []byte("[redacted]"))
}
func (g githubProjectClient) rest(ctx context.Context, method, path string, query url.Values, input, out any) (bool, error) {
	// Paths are composed exclusively from validated repository/number references
	// and fixed suffixes. Reject host, query or path injection defensively.
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\") || strings.Contains(path, "//") {
		return false, githubFailure("invalid_argument", "invalid GitHub REST path")
	}
	var body []byte
	var err error
	if input != nil {
		body, err = json.Marshal(input)
		if err != nil {
			return false, githubFailure("invalid_argument", "invalid request body")
		}
	}
	write := method != http.MethodGet
	token := g.config.PAT
	if len(token) < 20 || len(token) > 1024 || !githubPATPattern.MatchString(token) {
		return false, githubFailure("authentication_failed", "GitHub PAT required")
	}
	endpoint := "https://api.github.com" + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
		if err != nil {
			return false, githubFailure("invalid_argument", "invalid GitHub REST request")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2026-03-10")
		req.Header.Set("User-Agent", "LeafAI-machine")
		if input != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := g.http.Do(req)
		if err != nil {
			e := githubTransportFailure(write, "transport_error")
			if ctx.Err() != nil {
				e.Code = "cancelled"
				e.Retryable = false
				return false, e
			}
			if !write && attempt == 0 && githubWait(ctx, time.Second) {
				continue
			}
			return false, e
		}
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			e := githubHTTPFailure(res, write)
			// Recognize documented absence, not every 404 (which may hide permissions).
			var failure struct {
				Message string `json:"message"`
			}
			errorBody, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
			if json.Unmarshal(errorBody, &failure) == nil {
				if method == http.MethodGet && strings.HasSuffix(path, "/parent") && res.StatusCode == 404 && failure.Message == "No parent issue found" {
					e.Code = "no_parent"
					e.Message = "issue has no parent"
				}
				if res.StatusCode == 403 && strings.Contains(strings.ToLower(failure.Message), "rate limit") {
					e.Code = "rate_limited"
					e.Retryable = !write
				}
			}
			delay := time.Second
			if s := res.Header.Get("Retry-After"); s != "" {
				n, err := strconv.Atoi(s)
				if err != nil || n > 2 || n < 0 {
					delay = 0
				} else {
					delay = time.Duration(n) * time.Second
				}
			}
			if e.Code == "rate_limited" {
				delay = 0
			} // Do not exacerbate primary or secondary rate limits.
			res.Body.Close()
			if e.Retryable && attempt == 0 && delay > 0 && githubWait(ctx, delay) {
				continue
			}
			return false, e
		}
		raw, err := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
		res.Body.Close()
		if err != nil || len(raw) > 4<<20 {
			return false, githubTransportFailure(write, "response_unavailable")
		}
		if out != nil {
			if err = json.Unmarshal(githubRedact(raw, token), out); err != nil {
				return false, githubTransportFailure(write, "invalid_response")
			}
		}
		next := false
		for _, link := range res.Header.Values("Link") {
			if strings.Contains(link, `rel="next"`) {
				next = true
			}
		}
		return next, nil
	}
	return false, githubTransportFailure(write, "transport_error")
}
func githubWait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

type GitHubRESTPage struct {
	Page    int `json:"page,omitempty"`
	PerPage int `json:"per_page,omitempty"`
}
type GitHubPageResult[T any] struct {
	Items    []T  `json:"items"`
	Page     int  `json:"page"`
	PerPage  int  `json:"per_page"`
	HasNext  bool `json:"has_next"`
	NextPage int  `json:"next_page,omitempty"`
}

func (p GitHubRESTPage) params() (url.Values, GitHubRESTPage, error) {
	if p.Page == 0 {
		p.Page = 1
	}
	if p.PerPage == 0 {
		p.PerPage = 20
	}
	if p.Page < 1 || p.Page > 10000 || p.PerPage < 1 || p.PerPage > 100 {
		return nil, p, githubFailure("invalid_argument", "invalid page/per_page")
	}
	return url.Values{"page": {strconv.Itoa(p.Page)}, "per_page": {strconv.Itoa(p.PerPage)}}, p, nil
}
func githubPage[T any](items []T, p GitHubRESTPage, next bool) GitHubPageResult[T] {
	if items == nil {
		items = []T{}
	}
	r := GitHubPageResult[T]{Items: items, Page: p.Page, PerPage: p.PerPage, HasNext: next}
	if next {
		r.NextPage = p.Page + 1
	}
	return r
}
