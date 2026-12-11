package observer

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

type gerritAccount struct {
	ID       int64  `json:"_account_id"`
	Username string `json:"username,omitempty"`
	Name     string `json:"name,omitempty"`
	Email    string `json:"email,omitempty"`
}

type gerritChange struct {
	BrowserURI      string         `json:"-"`
	Number          int64          `json:"_number"`
	Project         string         `json:"project"`
	Branch          string         `json:"branch"`
	ChangeID        string         `json:"change_id"`
	Subject         string         `json:"subject"`
	Status          string         `json:"status"`
	Owner           *gerritAccount `json:"owner"`
	Updated         string         `json:"updated"`
	Created         optionalDate   `json:"created"`
	Submitted       optionalDate   `json:"submitted"`
	CurrentRevision string         `json:"current_revision"`
	CurrentPatchset *int           `json:"current_revision_number"`
	Revisions       map[string]struct {
		Number int    `json:"_number"`
		Ref    string `json:"ref"`
		Commit *struct {
			Commit  string `json:"commit"`
			Parents []struct {
				Commit string `json:"commit"`
			} `json:"parents"`
		} `json:"commit"`
	} `json:"revisions"`
	Labels             *map[string]gerritLabel     `json:"labels"`
	Reviewers          *map[string][]gerritAccount `json:"reviewers"`
	Messages           *[]gerritComment            `json:"messages"`
	HasMore            bool                        `json:"_more_changes"`
	WorkInProgress     *bool                       `json:"work_in_progress"`
	SubmitRequirements []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"submit_requirements"`
	Submittable *bool `json:"submittable"`
	Mergeable   *bool `json:"mergeable"`
}

type gerritLabel struct {
	Approved    *gerritAccount `json:"approved,omitempty"`
	Rejected    *gerritAccount `json:"rejected,omitempty"`
	Recommended *gerritAccount `json:"recommended,omitempty"`
	Disliked    *gerritAccount `json:"disliked,omitempty"`
	Votes       []struct {
		gerritAccount
		Value *int `json:"value"`
	} `json:"all,omitempty"`
	Values map[string]string `json:"values,omitempty"`
}

type gerritMergeableInfo struct {
	Mergeable  *bool    `json:"mergeable"`
	Conflicts  []string `json:"conflicts"`
	SubmitType string   `json:"submit_type"`
	Strategy   string   `json:"strategy"`
}

type gerritComment struct {
	ID             string        `json:"id,omitempty"`
	Author         gerritAccount `json:"author"`
	Message        string        `json:"message"`
	Tag            string        `json:"tag,omitempty"`
	Patchset       int           `json:"patch_set,omitempty"`
	RevisionNumber int           `json:"_revision_number,omitempty"`
	Line           int           `json:"line,omitempty"`
	Side           string        `json:"side,omitempty"`
	InReplyTo      string        `json:"in_reply_to,omitempty"`
	Unresolved     *bool         `json:"unresolved,omitempty"`
	Range          *struct {
		StartLine      int `json:"start_line"`
		StartCharacter int `json:"start_character"`
		EndLine        int `json:"end_line"`
		EndCharacter   int `json:"end_character"`
	} `json:"range,omitempty"`
	Updated string `json:"updated,omitempty"`
	Date    string `json:"date,omitempty"`
}

func (a *adapter) gerritRef(change gerritChange) (reviewRef, error) {
	if change.Number <= 0 {
		return reviewRef{}, errors.New("Gerrit response is missing the change number")
	}
	path := "/c/" + strconv.FormatInt(change.Number, 10)
	if change.Project != "" {
		segments := strings.Split(change.Project, "/")
		for i, segment := range segments {
			segments[i] = url.PathEscape(segment)
		}
		path = "/c/" + strings.Join(segments, "/") + "/+/" + strconv.FormatInt(change.Number, 10)
	}
	uri := a.node(path)
	if original := a.gerritSourceLink(change.BrowserURI, change.Number, change.Project); original != "" {
		uri = original
	}
	var merge string
	switch change.Status {
	case "NEW", "DRAFT":
		merge = "open"
	case "MERGED":
		merge = "merged"
	case "ABANDONED":
		merge = "abandoned"
	}
	return reviewRef{
		key: fmt.Sprintf("gerrit:%s/%d", a.instance(), change.Number), uri: uri,
		title: change.Subject, project: change.Project, number: change.Number,
		updatedAt: gerritTime(change.Updated).UTC(),
	}.withEvidence(merge, gerritTime(string(change.Created))), nil
}

func (a *adapter) gerritSourceLink(raw string, number int64, project string) string {
	u, err := url.Parse(raw)
	if err != nil || !a.sameOrigin(u) {
		return ""
	}
	classic := strings.HasPrefix(u.Fragment, "/c/")
	if !classic && !strings.HasPrefix(u.Path, a.base.Path+"/c/") {
		return ""
	}
	u.RawQuery, u.ForceQuery, u.RawFragment = "", false, ""
	if classic {
		u.Fragment, _, _ = strings.Cut(u.Fragment, "?")
		u.Fragment, _, _ = strings.Cut(u.Fragment, "#")
	} else {
		u.Fragment = ""
	}
	for _, value := range []string{u.Path, u.Fragment} {
		if strings.ContainsAny(value, "\\\r\n\x00") {
			return ""
		}
		for _, segment := range strings.Split(value, "/") {
			if segment == "." || segment == ".." {
				return ""
			}
		}
	}
	uri := u.String()
	ref, ok := a.refFromURL(uri)
	if !ok || ref.number != number || ref.project != "" && project != "" && ref.project != project {
		return ""
	}
	return uri
}

func (a *adapter) gerritSSHSourceAgrees(change gerritChange) bool {
	if a.gerritSourceLink(change.BrowserURI, change.Number, change.Project) != "" {
		return true
	}
	// Older Gerrit versions can report a short numeric URL. Keep the canonical
	// display link while recognizing the alias at the configured root.
	u, err := url.Parse(change.BrowserURI)
	if err != nil || !a.sameOrigin(u) || strings.HasPrefix(u.Fragment, "/c/") {
		return false
	}
	path, ok := strings.CutPrefix(strings.TrimSuffix(u.Path, "/"), a.base.Path+"/")
	return ok && strings.Trim(path, "0123456789") == "" && reviewNumber(path, "/") == change.Number
}

func (a *adapter) changesEndpoint() string {
	if a.token != "" {
		return "/a/changes/"
	}
	return "/changes/"
}

func (a *adapter) discoverGerrit(ctx context.Context, cutoff time.Time) ([]reviewRef, error) {
	projectTerms := make([]string, 0, len(a.projects))
	for _, project := range a.projects {
		projectTerms = append(projectTerms, "project:"+strconv.Quote(project))
	}
	var items []reviewRef
	positions := make(map[string]int)
	for _, match := range []struct{ filter, reason string }{
		{"owner", "owned"}, {"reviewer", "review_requested"},
	} {
		for _, state := range []string{"open", "merged"} {
			query := []string{match.filter + ":" + strconv.Quote(a.user), "status:" + state}
			if len(projectTerms) > 0 {
				query = append(query, "("+strings.Join(projectTerms, " OR ")+")")
			}
			query = append(query, "after:"+strconv.Quote(cutoff.Truncate(time.Second).Format("2006-01-02 15:04:05 -0700")))
			rows, err := a.gerritPages(ctx, strings.Join(query, " "), func(change gerritChange) error {
				return validateDiscoveredTime(gerritTime(change.Updated), cutoff)
			})
			if err != nil {
				return nil, err
			}
			for _, change := range rows {
				if a.transport == "ssh" && match.reason == "owned" && change.Owner != nil &&
					gerritAssignment(a.user, []gerritAccount{*change.Owner}) == "not_assigned" {
					continue
				}
				// The wire filter is rounded down to whole seconds. Admit only
				// changes whose reported update falls inside the exact window.
				if gerritTime(change.Updated).Before(cutoff) {
					continue
				}
				item, err := a.gerritRef(change)
				if err != nil {
					return nil, err
				}
				items = mergeReason(items, positions, item, match.reason)
			}
		}
	}
	return items, nil
}

func (a *adapter) gerritPages(ctx context.Context, query string, validate func(gerritChange) error) ([]gerritChange, error) {
	if a.transport == "ssh" {
		return a.gerritSSHPages(ctx, query, validate)
	}
	var rows []gerritChange
	seen := make(map[int64]bool)
	q := url.Values{"q": {query}, "n": {strconv.Itoa(pageSize)}}
	for page := 0; page < maxPages; page++ {
		q.Set("S", strconv.Itoa(len(rows)))
		var current []gerritChange
		if _, err := a.get(ctx, a.changesEndpoint(), q, &current); err != nil {
			return nil, err
		}
		if page > 0 && len(current) == 0 {
			return nil, errors.New("Gerrit ended pagination before the advertised next page")
		}
		for _, item := range current {
			if err := validate(item); err != nil {
				return nil, err
			}
			if seen[item.Number] {
				return nil, errors.New("Gerrit pagination returned a duplicate change")
			}
			seen[item.Number] = true
		}
		rows = append(rows, current...)
		if len(current) == 0 || !current[len(current)-1].HasMore {
			return rows, nil
		}
	}
	return nil, errors.New("Gerrit pagination exceeded the page limit")
}

func gerritTime(raw string) time.Time {
	t, _ := time.Parse("2006-01-02 15:04:05", raw)
	if t.IsZero() {
		t, _ = time.Parse(time.RFC3339Nano, raw)
	}
	return t
}

func (a *adapter) gerritDetailRef(change gerritChange, requested reviewRef) (reviewRef, error) {
	resolved, err := a.gerritRef(change)
	if err != nil {
		return reviewRef{}, err
	}
	if change.Number != requested.number || requested.key != "" && resolved.key != requested.key ||
		requested.project != "" && change.Project != requested.project ||
		requested.watchedProject != "" && change.Project != requested.watchedProject ||
		requested.changeID != "" && change.ChangeID != requested.changeID {
		return reviewRef{}, errors.New("Gerrit returned a different or incomplete change identity")
	}
	if change.Status == "" {
		return reviewRef{}, errors.New("Gerrit response is missing change status")
	}
	return resolved, nil
}

func (c gerritChange) confirmMergeBranch(fields map[string]any, requested reviewRef, identityConfirmed bool) (bool, error) {
	if requested.branch != "" && c.Branch != requested.branch {
		if !identityConfirmed || requested.changeID == "" || requested.project == "" && requested.watchedProject == "" {
			return false, errors.New("Gerrit returned a different or incomplete change identity")
		}
		if c.Status != "NEW" && c.Status != "DRAFT" {
			// A move can be followed by submission between polls. Display the
			// new branch, but only open detail can establish a new baseline.
			fields["gerrit_evidence_branch"] = requested.branch
			return false, nil
		}
	}
	if identityConfirmed {
		fields["gerrit_evidence_branch"] = c.Branch
	}
	return identityConfirmed, nil
}

func (c gerritChange) detailFields(ref reviewRef, transport string) map[string]any {
	merge := ref.merge
	if merge == "" {
		merge = "unknown"
	}
	fields := map[string]any{"provider": "gerrit", "transport": transport, "change_number": c.Number,
		"merge": merge, "gerrit_status": c.Status}
	for name, value := range map[string]string{"title": c.Subject, "gerrit_project": c.Project,
		"branch": c.Branch, "change_id": c.ChangeID, "revision": c.CurrentRevision} {
		if value != "" {
			fields[name] = value
		}
	}
	return fields
}

func (c gerritChange) hasCompleteIdentity() bool {
	return c.Number > 0 && strings.TrimSpace(c.Project) != "" && strings.TrimSpace(c.Branch) != "" &&
		strings.TrimSpace(c.ChangeID) != "" && strings.TrimSpace(c.CurrentRevision) != ""
}

func (c gerritChange) hasConsistentMergeTime(submitted time.Time) bool {
	if c.Status != "MERGED" || submitted.Unix() <= 0 || submitted.Year() < 1970 || submitted.Year() > 9999 {
		return false
	}
	updated, created := gerritTime(c.Updated), gerritTime(string(c.Created))
	return !updated.IsZero() && !submitted.After(updated) && (created.IsZero() || !submitted.Before(created))
}

func setGerritMergeEvidence(fields map[string]any, submitted time.Time, source string) {
	fields["gerrit_merged_at"] = timestamp(submitted)
	fields["gerrit_merge_source"] = source
}

func (c gerritChange) restCurrentPatchset() int {
	revision, ok := c.Revisions[c.CurrentRevision]
	if !ok || strings.TrimSpace(c.CurrentRevision) == "" || revision.Number <= 0 ||
		c.CurrentPatchset != nil && *c.CurrentPatchset != revision.Number ||
		!gerritPatchRefMatches(revision.Ref, c.Number, int64(revision.Number)) ||
		revision.Commit != nil && revision.Commit.Commit != "" && revision.Commit.Commit != c.CurrentRevision {
		return 0
	}
	for head, other := range c.Revisions {
		if head != c.CurrentRevision && other.Number == revision.Number {
			return 0
		}
	}
	return revision.Number
}

func gerritPatchRefMatches(ref string, changeNumber, patchset int64) bool {
	return ref == "" || ref == fmt.Sprintf("refs/changes/%02d/%d/%d", changeNumber%100, changeNumber, patchset)
}

func (a *adapter) fetchGerrit(ctx context.Context, ref reviewRef) (externalSnapshot, error) {
	if a.transport == "ssh" {
		return a.fetchGerritSSH(ctx, ref)
	}
	endpoint := a.changesEndpoint() + strconv.FormatInt(ref.number, 10)
	var change gerritChange
	options := url.Values{"o": {"CURRENT_REVISION", "CURRENT_COMMIT", "DETAILED_LABELS", "DETAILED_ACCOUNTS", "MESSAGES", "SUBMITTABLE", "SUBMIT_REQUIREMENTS"}}
	_, err := a.get(ctx, endpoint+"/detail", options, &change)
	var unsupported *httpStatusError
	if errors.As(err, &unsupported) && unsupported.status == 400 {
		options["o"] = options["o"][:len(options["o"])-1]
		_, err = a.get(ctx, endpoint+"/detail", options, &change)
	}
	if err != nil {
		return externalSnapshot{}, fmt.Errorf("Gerrit change: %w", err)
	}
	authoritative, err := a.gerritDetailRef(change, ref)
	if err != nil {
		return externalSnapshot{}, err
	}
	fields := change.detailFields(authoritative, "http")
	patchset := change.restCurrentPatchset()
	identityConfirmed, err := change.confirmMergeBranch(fields, ref, patchset > 0 && change.hasCompleteIdentity())
	if err != nil {
		return externalSnapshot{}, err
	}
	var comments map[string][]gerritComment
	if _, err := a.get(ctx, endpoint+"/comments", nil, &comments); err != nil {
		return externalSnapshot{}, fmt.Errorf("Gerrit comments: %w", err)
	}
	fields["comments"] = comments
	a.setGerritOwner(fields, change.Owner)
	// Gerrit omits work_in_progress when false.
	draft := change.Status == "DRAFT" || change.WorkInProgress != nil && *change.WorkInProgress
	fields["draft"] = draft
	mergeable := a.gerritMergeable(ctx, endpoint, change, draft, identityConfirmed)
	setGerritSubmission(fields, change, draft, mergeable.Mergeable)
	if identityConfirmed && change.Status == "NEW" && !draft &&
		(mergeable.hasConflict() || a.gerritBranchHasConflict(ctx, change, mergeable)) {
		fields["gerrit_conflict"] = true
	}
	if err := ctx.Err(); err != nil {
		return externalSnapshot{}, err
	}
	if change.SubmitRequirements != nil {
		fields["submit_requirements"] = change.SubmitRequirements
	}
	head := change.CurrentRevision
	if patchset > 0 {
		fields["patchset"] = patchset
		revision := change.Revisions[head]
		if revision.Commit != nil && len(revision.Commit.Parents) == 1 && revision.Commit.Parents[0].Commit != "" {
			fields["base_revision"] = revision.Commit.Parents[0].Commit
		}
	}
	if submitted := gerritTime(string(change.Submitted)); identityConfirmed && change.hasConsistentMergeTime(submitted) {
		setGerritMergeEvidence(fields, submitted, "rest_submitted")
	}
	fields["review_assignment"] = "unknown"
	fields["review_assignment_account"] = a.user
	if change.Reviewers != nil {
		reviewers, provided := (*change.Reviewers)["REVIEWER"]
		fields["reviewers"] = *change.Reviewers
		if !provided || reviewers != nil {
			fields["review_assignment"] = gerritAssignment(a.user, reviewers)
			if len(reviewers) == 0 {
				fields["review"] = "not_requested"
			} else {
				fields["review"] = "pending"
			}
		}
	}
	feedback := a.gerritFeedback(change, comments)
	if change.Labels != nil {
		fields["external_labels"] = *change.Labels
		for label, votes := range *change.Labels {
			sort.Slice(votes.Votes, func(i, j int) bool {
				return gerritActorID(votes.Votes[i].gerritAccount) < gerritActorID(votes.Votes[j].gerritAccount)
			})
			if label == "Verified" {
				if status := gerritCI(votes); head != "" && status != "" {
					fields["ci"] = map[string]any{"status": status, "revision": head, "label": label}
				}
				continue
			}
			if label == "Code-Review" && votes.Approved != nil {
				fields["review"] = "approved"
			}
			for _, vote := range votes.Votes {
				if vote.Value == nil || *vote.Value >= 0 || a.ignoreGerritActor(vote.gerritAccount, change.Owner) {
					continue
				}
				account := gerritActorID(vote.gerritAccount)
				if account == "" {
					continue
				}
				feedback = append(feedback, map[string]any{
					"key":  "gerrit:vote:" + label + ":" + account,
					"kind": "vote", "label": label, "actor": account, "value": *vote.Value,
				})
			}
		}
	}
	if change.Messages != nil {
		for i := range *change.Messages {
			message := &(*change.Messages)[i]
			message.Date = timeValue(gerritTime(message.Date))
		}
		fields["messages"] = *change.Messages
	}
	if len(feedback) > 0 && fields["review"] != "approved" {
		fields["review"] = "feedback"
	}
	sort.Slice(feedback, func(i, j int) bool { return feedback[i]["key"].(string) < feedback[j]["key"].(string) })
	fields["feedback"] = feedback
	return externalSnapshot{ref: authoritative, updatedAt: gerritTime(change.Updated), fields: fields, gerritIdentityConfirmed: identityConfirmed}, nil
}

func (a *adapter) setGerritOwner(fields map[string]any, owner *gerritAccount) {
	if owner == nil {
		setOwnership(fields, a.user, "unknown")
		return
	}
	fields["owner"] = *owner
	setOwnership(fields, a.user, gerritAssignment(a.user, []gerritAccount{*owner}))
}

func gerritAssignment(account string, reviewers []gerritAccount) string {
	if id, err := strconv.ParseInt(account, 10, 64); err == nil && id > 0 {
		return reviewerAssignment(strconv.FormatInt(id, 10), reviewers, func(reviewer gerritAccount) string {
			if reviewer.ID == 0 {
				return ""
			}
			return strconv.FormatInt(reviewer.ID, 10)
		})
	}
	if strings.Contains(account, "@") {
		return reviewerAssignment(account, reviewers, func(reviewer gerritAccount) string {
			return reviewer.Email
		})
	}
	return reviewerAssignment(account, reviewers, func(reviewer gerritAccount) string {
		return reviewer.Username
	})
}

func gerritActorID(account gerritAccount) string {
	if account.ID != 0 {
		return strconv.FormatInt(account.ID, 10)
	}
	if account.Username != "" {
		return account.Username
	}
	return account.Email
}

func gerritCI(label gerritLabel) string {
	passed := label.Approved != nil
	if label.Rejected != nil {
		return "failed"
	}
	for _, vote := range label.Votes {
		if vote.Value == nil {
			continue
		}
		if *vote.Value < 0 {
			return "failed"
		}
		passed = passed || *vote.Value > 0
	}
	if passed {
		return "passed"
	}
	return ""
}

func (a *adapter) ignoreGerritActor(account gerritAccount, owner *gerritAccount) bool {
	return a.ignoreActor(gerritActorID(account)) || a.ignoreActor(account.Username) || a.ignoreActor(account.Email) ||
		owner != nil && owner.ID != 0 && owner.ID == account.ID
}

func (a *adapter) gerritFeedback(change gerritChange, comments map[string][]gerritComment) []map[string]any {
	feedback := make([]map[string]any, 0)
	add := func(kind, path string, comment gerritComment) {
		if comment.ID == "" || comment.Message == "" || strings.HasPrefix(comment.Tag, "autogenerated:") ||
			a.ignoreGerritActor(comment.Author, change.Owner) || comment.Unresolved != nil && !*comment.Unresolved {
			return
		}
		patchset := comment.Patchset
		if patchset == 0 {
			patchset = comment.RevisionNumber
		}
		item := map[string]any{
			"key": "gerrit:" + kind + ":" + comment.ID, "kind": kind, "actor": gerritActorID(comment.Author),
			"body": comment.Message, "path": path, "patchset": patchset,
			"line": comment.Line, "side": comment.Side, "range": comment.Range,
			"in_reply_to": comment.InReplyTo, "unresolved": comment.Unresolved,
		}
		observed := gerritTime(comment.Updated)
		if observed.IsZero() {
			observed = gerritTime(comment.Date)
		}
		if !observed.IsZero() {
			item["observed_comment_at"] = timestamp(observed)
		}
		feedback = append(feedback, item)
	}
	closed := closedGerritThreads(comments)
	for path, thread := range comments {
		for _, comment := range thread {
			if !closed[comment.ID] {
				add("comment", path, comment)
			}
		}
	}
	if change.Messages != nil {
		for _, message := range *change.Messages {
			add("message", "", message)
		}
	}
	return feedback
}

// Gerrit stores the thread state at the time each reply was made. Resolve the
// current state from the most recent reply while retaining the complete thread.
func closedGerritThreads(paths map[string][]gerritComment) map[string]bool {
	comments := make(map[string]gerritComment)
	for _, notes := range paths {
		for _, comment := range notes {
			if comment.ID != "" {
				comments[comment.ID] = comment
			}
		}
	}
	type state struct {
		updated    string
		unresolved bool
		depth      int
	}
	states := make(map[string]state)
	roots := make(map[string]string, len(comments))
	for id, comment := range comments {
		root := id
		depth := 0
		for depth < len(comments) {
			parent, ok := comments[comments[root].InReplyTo]
			if !ok {
				break
			}
			root = parent.ID
			depth++
		}
		if depth == len(comments) {
			continue
		}
		roots[id] = root
		previous, known := states[root]
		if comment.Unresolved != nil && (!known || comment.Updated > previous.updated ||
			comment.Updated == previous.updated && depth > previous.depth) {
			states[root] = state{comment.Updated, *comment.Unresolved, depth}
		}
	}
	closed := make(map[string]bool)
	for id, root := range roots {
		if latest, known := states[root]; known && !latest.unresolved {
			closed[id] = true
		}
	}
	return closed
}

func (a *adapter) gerritMergeable(ctx context.Context, endpoint string, change gerritChange, draft, identityConfirmed bool) gerritMergeableInfo {
	reported := gerritMergeableInfo{Mergeable: change.Mergeable}
	if change.Mergeable != nil && *change.Mergeable || change.Status != "NEW" || draft || change.CurrentRevision == "" {
		return reported
	}
	if !identityConfirmed && (change.Mergeable != nil || change.Submittable == nil || !*change.Submittable) {
		return reported
	}
	var response gerritMergeableInfo
	path := endpoint + "/revisions/" + url.PathEscape(change.CurrentRevision) + "/mergeable"
	if _, err := a.get(ctx, path, nil, &response); err != nil || response.Mergeable == nil {
		// This optional endpoint cannot invalidate an otherwise current review or its submit rules.
		return reported
	}
	return response
}

func (info gerritMergeableInfo) hasConflict() bool {
	if info.Mergeable == nil || *info.Mergeable {
		return false
	}
	for _, path := range info.Conflicts {
		if strings.TrimSpace(path) != "" {
			return true
		}
	}
	return false
}

func (a *adapter) gerritBranchHasConflict(ctx context.Context, change gerritChange, revision gerritMergeableInfo) bool {
	// A negative revision check can have several causes. The branch check can
	// name conflict paths for the same merge-style strategy and submit type.
	if revision.Mergeable == nil || *revision.Mergeable || revision.Strategy == "" ||
		(revision.SubmitType != "MERGE_ALWAYS" && revision.SubmitType != "MERGE_IF_NECESSARY") {
		return false
	}
	path := a.gerritProjectPrefix() + url.PathEscape(change.Project) + "/branches/" + url.PathEscape(change.Branch) + "/mergeable"
	query := url.Values{"source": {change.CurrentRevision}}
	var result gerritMergeableInfo
	_, err := a.get(ctx, path, query, &result)
	return err == nil && result.SubmitType == revision.SubmitType && result.Strategy == revision.Strategy && result.hasConflict()
}

func isGerritCommitID(value string) bool {
	if len(value) != 40 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func setGerritSubmission(fields map[string]any, change gerritChange, draft bool, mergeable *bool) {
	if change.Submittable != nil {
		fields["gerrit_submittable"] = *change.Submittable
	}
	if mergeable != nil {
		fields["gerrit_mergeable"] = *mergeable
		if *mergeable && change.Status == "NEW" && strings.TrimSpace(change.CurrentRevision) != "" {
			fields["gerrit_conflict"] = false
		}
	}
	fields["mergeability"] = gerritMergeability(change, draft, mergeable)
}

func gerritMergeability(change gerritChange, draft bool, mergeable *bool) string {
	if change.Status == "MERGED" || change.Status == "ABANDONED" || draft ||
		change.Submittable != nil && !*change.Submittable || mergeable != nil && !*mergeable {
		return "blocked"
	}
	if change.Status == "NEW" && change.CurrentRevision != "" && change.Submittable != nil &&
		*change.Submittable && mergeable != nil && *mergeable {
		return "eligible"
	}
	return "unknown"
}
