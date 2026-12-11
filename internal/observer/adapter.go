package observer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	pageSize = 100
	maxPages = 1000
)

type sourceConfig struct {
	provider             string
	transport            string
	executable           string
	sshAlias             string
	rawURL               string
	user                 string
	token                string
	projects             []string
	botUsers             []string
	glabExplicitEndpoint bool
}

// Optional creation metadata can be unusable even when the rest of a row is valid.
type optionalDate string

func (d *optionalDate) UnmarshalJSON(raw []byte) error {
	var value string
	_ = json.Unmarshal(raw, &value)
	*d = optionalDate(value)
	return nil
}

type reviewRef struct {
	key                      string
	uri                      string
	title                    string
	project                  string
	watchedProject           string
	branch                   string
	changeID                 string
	number                   int64
	projectID                int64
	updatedAt                time.Time
	createdAt                time.Time
	merge                    string
	mergeUpdatedAt           time.Time
	reasons                  []string
	needsGerritMergeEvidence bool
}

type externalSnapshot struct {
	ref                     reviewRef
	updatedAt               time.Time
	fields                  map[string]any
	gerritIdentityConfirmed bool
}

type adapter struct {
	sourceConfig
	base           *url.URL
	client         *http.Client
	glabExecutable string
}

func parseInstanceURL(raw string) (*url.URL, error) {
	base, err := url.Parse(raw)
	if err != nil || base == nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" ||
		base.User != nil || base.RawQuery != "" || base.Fragment != "" || base.ForceQuery {
		return nil, errors.New("source URL must be an HTTP(S) instance URL without credentials, query or fragment")
	}
	base.Host = strings.ToLower(base.Host)
	if base.Scheme == "https" && base.Port() == "443" || base.Scheme == "http" && base.Port() == "80" {
		base.Host = strings.TrimSuffix(base.Host, ":"+base.Port())
	}
	base.Path = strings.TrimRight(base.Path, "/")
	base.RawPath = strings.TrimRight(base.RawPath, "/")
	return base, nil
}

func newAdapter(cfg sourceConfig) (*adapter, error) {
	base, err := parseInstanceURL(cfg.rawURL)
	if err != nil {
		return nil, err
	}
	if cfg.provider == "gerrit" && cfg.token != "" && cfg.user == "" {
		return nil, errors.New("Gerrit HTTP credentials require an account")
	}
	if cfg.transport == "" {
		cfg.transport = "http"
	}
	a := &adapter{sourceConfig: cfg, base: base}
	switch cfg.transport {
	case "glab":
		if cfg.provider != "gitlab" {
			return nil, errors.New("glab transport is supported only for GitLab")
		}
		return a, a.initGlab()
	case "ssh":
		if cfg.provider != "gerrit" {
			return nil, errors.New("ssh transport is supported only for Gerrit")
		}
		return a, a.initGerritSSH()
	case "http":
	default:
		return nil, errors.New("unsupported SCM transport")
	}
	a.client = &http.Client{
		Timeout: 25 * time.Second,
		CheckRedirect: func(req *http.Request, previous []*http.Request) error {
			if len(previous) >= 4 || !a.apiURL(req.URL) ||
				a.gerritMergeabilityURL(previous[0].URL) || a.gerritMergeabilityURL(req.URL) {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	return a, nil
}

func (a *adapter) kind() string {
	if a.provider == "gitlab" {
		return "gitlab_mr"
	}
	return "gerrit_change"
}

func (a *adapter) instance() string {
	return a.base.String()
}

func (a *adapter) sameOrigin(u *url.URL) bool {
	return u.User == nil && u.Scheme == a.base.Scheme &&
		strings.EqualFold(u.Hostname(), a.base.Hostname()) && port(u) == port(a.base)
}

func port(u *url.URL) string {
	if u.Port() != "" {
		return u.Port()
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func (a *adapter) apiURL(u *url.URL) bool {
	prefix := "/api/v4/"
	if a.provider == "gerrit" {
		prefix = "/changes/"
		if a.token != "" {
			prefix = "/a/changes/"
		}
	}
	return a.sameOrigin(u) && (strings.HasPrefix(u.EscapedPath(), a.base.EscapedPath()+prefix) || a.gerritBranchMergeableURL(u))
}

func (a *adapter) gerritProjectPrefix() string {
	if a.token != "" {
		return "/a/projects/"
	}
	return "/projects/"
}

func (a *adapter) gerritMergeabilityURL(u *url.URL) bool {
	if a.provider != "gerrit" {
		return false
	}
	if a.gerritBranchMergeableURL(u) {
		return true
	}
	path, ok := strings.CutPrefix(u.EscapedPath(), a.base.EscapedPath()+a.changesEndpoint())
	parts := strings.Split(path, "/")
	return ok && len(parts) == 4 && parts[1] == "revisions" && parts[3] == "mergeable"
}

func (a *adapter) gerritBranchMergeableURL(u *url.URL) bool {
	if a.provider != "gerrit" {
		return false
	}
	path, ok := strings.CutPrefix(u.EscapedPath(), a.base.EscapedPath()+a.gerritProjectPrefix())
	parts := strings.Split(path, "/")
	if !ok || len(parts) != 4 || parts[1] != "branches" || parts[3] != "mergeable" {
		return false
	}
	for _, segment := range []string{parts[0], parts[2]} {
		decoded, err := url.PathUnescape(segment)
		if err != nil || strings.ContainsAny(decoded, "\\%\r\n\x00") {
			return false
		}
		for _, part := range strings.Split(decoded, "/") {
			if part == "" || part == "." || part == ".." {
				return false
			}
		}
	}
	query, err := url.ParseQuery(u.RawQuery)
	return err == nil && len(query) == 1 && len(query["source"]) == 1 && isGerritCommitID(query.Get("source"))
}

func (a *adapter) node(path string) string {
	return a.instance() + path
}

func (a *adapter) discover(ctx context.Context, after, started time.Time, history time.Duration) ([]reviewRef, error) {
	if history <= 0 || started.IsZero() || after.After(started) {
		return nil, errors.New("invalid Discovery time window")
	}
	cutoff := started.Add(-history)
	if after.After(cutoff) {
		cutoff = after
	}
	if a.provider == "gitlab" {
		return a.discoverGitLab(ctx, cutoff.UTC())
	}
	return a.discoverGerrit(ctx, cutoff.UTC())
}

// Check the provider's issued cutoff separately from the exact local boundary.
// Both APIs accept a seconds-precision date filter. Returning an older row
// indicates an unreliable scan (for example, an unsupported query operator).
func validateDiscoveredTime(updated, cutoff time.Time) error {
	switch {
	case updated.IsZero():
		return errors.New("Discovery response lacks a valid update timestamp")
	case updated.Before(cutoff.Truncate(time.Second)):
		return errors.New("Discovery response contains an update older than the requested filter")
	case updated.After(time.Now().Add(time.Second)):
		return errors.New("Discovery response contains an update timestamp ahead of the receiving clock")
	default:
		return nil
	}
}

func (a *adapter) fetch(ctx context.Context, ref reviewRef) (externalSnapshot, error) {
	if a.provider == "gitlab" {
		return a.fetchGitLab(ctx, ref)
	}
	return a.fetchGerrit(ctx, ref)
}

func (a *adapter) refFromURL(raw string) (reviewRef, bool) {
	var ref reviewRef
	u, err := url.Parse(raw)
	if err != nil || !a.sameOrigin(u) {
		return ref, false
	}
	path, ok := strings.CutPrefix(u.Path, a.base.Path+"/")
	if a.provider == "gerrit" && strings.HasPrefix(u.Fragment, "/c/") {
		// Classic Gerrit puts the change route in the fragment of its root page.
		if u.Path != a.base.Path && u.Path != a.base.Path+"/" {
			return ref, false
		}
		path, ok = strings.TrimPrefix(u.Fragment, "/"), true
	}
	if !ok {
		return ref, false
	}
	if a.provider == "gitlab" {
		project, number, ok := strings.Cut(path, "/-/merge_requests/")
		if !ok {
			project, number, ok = strings.Cut(path, "/merge_requests/")
		}
		if !ok || project == "" {
			return ref, false
		}
		ref.project = project
		ref.number = reviewNumber(number, "/")
	} else {
		path = strings.TrimPrefix(path, "c/")
		ref.project, ref.number = gerritReviewPath(path)
	}
	ref.uri = raw
	return ref, ref.number > 0
}

func gerritReviewPath(path string) (string, int64) {
	if project, number, ok := strings.Cut(path, "/+/"); ok {
		return project, reviewNumber(number, "/")
	}
	return "", reviewNumber(path, "/")
}

func reviewNumber(raw, separator string) int64 {
	part, _, _ := strings.Cut(raw, separator)
	value, _ := strconv.ParseInt(part, 10, 64)
	return value
}

func (a *adapter) location(raw, fallback string) string {
	if _, ok := a.refFromURL(raw); ok {
		return raw
	}
	return a.node(fallback)
}

// reviewerAssignment uses only the configured account's identity. A provider can
// return visible reviewer names while withholding the actual login identifier.
func reviewerAssignment[T any](account string, reviewers []T, identifier func(T) string) string {
	if len(reviewers) == 0 {
		return "not_assigned"
	}
	if account == "" {
		return "unknown"
	}
	unknown := false
	for _, reviewer := range reviewers {
		id := identifier(reviewer)
		if strings.EqualFold(account, id) {
			return "assigned"
		}
		unknown = unknown || id == ""
	}
	if unknown {
		return "unknown"
	}
	return "not_assigned"
}

func setOwnership(fields map[string]any, account, assignment string) {
	fields["owner_assignment_account"] = account
	switch assignment {
	case "assigned":
		fields["owner_assignment"] = "owned"
	case "not_assigned":
		fields["owner_assignment"] = "not_owned"
	default:
		fields["owner_assignment"] = "unknown"
	}
}

func (a *adapter) ignoreActor(account string) bool {
	if account == "" {
		return false
	}
	if strings.EqualFold(a.user, account) {
		return true
	}
	for _, bot := range a.botUsers {
		if strings.EqualFold(bot, account) {
			return true
		}
	}
	return false
}

type httpStatusError struct {
	status     int
	retryAfter time.Duration
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("source returned HTTP %d", e.status)
}

func (a *adapter) get(ctx context.Context, endpoint string, q url.Values, out any) (http.Header, error) {
	if a.transport == "glab" {
		return a.getGlab(ctx, endpoint, q, out)
	}
	u := a.node(endpoint)
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil || !a.apiURL(req.URL) {
		return nil, errors.New("invalid source API request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "pmc-observer/1")
	if a.token != "" {
		if a.provider == "gitlab" {
			req.Header.Set("PRIVATE-TOKEN", a.token)
		} else {
			req.SetBasicAuth(a.user, a.token)
		}
	}
	res, err := a.client.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errors.New("source request timed out")
		}
		return nil, errors.New("source connection failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, &httpStatusError{res.StatusCode, retryAfter(res.Header.Get("Retry-After"))}
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, sourceResponseLimit+1))
	if err != nil || len(body) > sourceResponseLimit {
		return nil, errors.New("source response is unreadable or too large")
	}
	if a.provider == "gerrit" {
		body = []byte(strings.TrimPrefix(string(body), ")]}'\n"))
	}
	return res.Header, decodeSourceJSON(body, out)
}

var errInvalidSourceJSON = errors.New("invalid JSON")

func decodeSourceJSON(body []byte, out any) error {
	if err := json.Unmarshal(body, out); err != nil || strings.TrimSpace(string(body)) == "null" {
		return fmt.Errorf("source returned an %w response", errInvalidSourceJSON)
	}
	return nil
}

func retryAfter(raw string) time.Duration {
	if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 && seconds <= 86400 {
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(raw); err == nil {
		return min(time.Until(date), 24*time.Hour)
	}
	return 0
}

func optionalEndpoint(err error) bool {
	var status *httpStatusError
	return errors.As(err, &status) && (status.status == 403 || status.status == 404 || status.status == 405)
}

func (ref reviewRef) withEvidence(merge string, created time.Time) reviewRef {
	ref.merge = merge
	if merge != "" {
		ref.mergeUpdatedAt = ref.updatedAt
	}
	if !created.IsZero() && !ref.updatedAt.IsZero() && !created.After(ref.updatedAt) {
		ref.createdAt = created.UTC()
	}
	return ref
}

func isTerminalMerge(merge string) bool {
	return merge == "merged" || merge == "closed" || merge == "abandoned"
}

func mergeReason(items []reviewRef, positions map[string]int, item reviewRef, reason string) []reviewRef {
	if position, found := positions[item.key]; found {
		previous := items[position]
		latest := previous
		if item.updatedAt.After(previous.updatedAt) {
			latest = item
		}
		latest.reasons = previous.reasons
		// A newer row without a known state cannot change the date of older
		// explicit evidence. For an equal-date conflict, keep terminal proof.
		if item.mergeUpdatedAt.After(previous.mergeUpdatedAt) ||
			(item.mergeUpdatedAt.Equal(previous.mergeUpdatedAt) && previous.merge == "open" && isTerminalMerge(item.merge)) {
			latest.merge, latest.mergeUpdatedAt = item.merge, item.mergeUpdatedAt
		} else {
			latest.merge, latest.mergeUpdatedAt = previous.merge, previous.mergeUpdatedAt
		}
		if previous.createdAt.IsZero() || (!item.createdAt.IsZero() && item.createdAt.Before(previous.createdAt)) {
			latest.createdAt = item.createdAt
		} else {
			latest.createdAt = previous.createdAt
		}
		items[position] = latest
		for _, previousReason := range latest.reasons {
			if previousReason == reason {
				return items
			}
		}
		items[position].reasons = append(latest.reasons, reason)
		return items
	}
	item.reasons = []string{reason}
	positions[item.key] = len(items)
	return append(items, item)
}
