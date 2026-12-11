package observer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var sshHostAlias = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (a *adapter) initGerritSSH() error {
	if !sshHostAlias.MatchString(a.sshAlias) {
		return errors.New("Gerrit SSH requires an SSH config Host alias")
	}
	for _, value := range append([]string{a.user}, a.projects...) {
		if strings.ContainsAny(value, "\r\n\x00") {
			return errors.New("Gerrit account and project filters must fit on one line")
		}
	}
	if a.executable == "" {
		a.executable = "ssh"
	}
	program, err := exec.LookPath(a.executable)
	if err != nil {
		return errors.New("Gerrit SSH executable is unavailable")
	}
	a.executable = program
	return nil
}

type sshInteger int64

func (n *sshInteger) UnmarshalJSON(raw []byte) error {
	value := string(raw)
	if len(raw) > 0 && raw[0] == '"' {
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
	}
	if value == "null" {
		return nil
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err == nil {
		*n = sshInteger(parsed)
	}
	return err
}

type gerritSSHChange struct {
	URL             string             `json:"url"`
	Number          sshInteger         `json:"number"`
	Project         string             `json:"project"`
	Branch          string             `json:"branch"`
	ID              string             `json:"id"`
	Subject         string             `json:"subject"`
	Status          string             `json:"status"`
	Owner           *gerritAccount     `json:"owner"`
	Updated         sshInteger         `json:"lastUpdated"`
	Created         json.RawMessage    `json:"createdOn"`
	WorkInProgress  *bool              `json:"wip"`
	Mergeable       *bool              `json:"mergeable"`
	CurrentPatchSet *gerritSSHPatchSet `json:"currentPatchSet"`
	PatchSets       []struct {
		Number    sshInteger      `json:"number"`
		Revision  string          `json:"revision"`
		Ref       string          `json:"ref"`
		Approvals json.RawMessage `json:"approvals"`
	} `json:"patchSets"`
	AllReviewers  *[]gerritAccount        `json:"allReviewers"`
	Comments      *[]gerritSSHComment     `json:"comments"`
	SubmitRecords []gerritSSHSubmitRecord `json:"submitRecords"`
}

type gerritSSHPatchSet struct {
	Number    sshInteger           `json:"number"`
	Revision  string               `json:"revision"`
	Ref       string               `json:"ref"`
	Parents   []string             `json:"parents"`
	Approvals *[]gerritSSHApproval `json:"approvals"`
	Comments  *[]gerritSSHComment  `json:"comments"`
}

type gerritSSHApproval struct {
	Type      string        `json:"type"`
	Value     *sshInteger   `json:"value"`
	By        gerritAccount `json:"by"`
	grantedOn sshInteger
}

func (a *gerritSSHApproval) UnmarshalJSON(raw []byte) error {
	type approval gerritSSHApproval
	wire := struct {
		*approval
		GrantedOn json.RawMessage `json:"grantedOn"`
	}{approval: (*approval)(a)}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	// A malformed optional timestamp cannot date the approval. Preserve the vote
	// for ordinary review observations and leave its snapshot representation alone.
	if len(wire.GrantedOn) > 0 {
		_ = json.Unmarshal(wire.GrantedOn, &a.grantedOn)
	}
	return nil
}

type gerritSSHComment struct {
	ID         string        `json:"id"`
	UUID       string        `json:"uuid"`
	Message    string        `json:"message"`
	Reviewer   gerritAccount `json:"reviewer"`
	Author     gerritAccount `json:"author"`
	Timestamp  sshInteger    `json:"timestamp"`
	Tag        string        `json:"tag"`
	File       string        `json:"file"`
	Line       int           `json:"line"`
	InReplyTo  string        `json:"inReplyTo"`
	Unresolved *bool         `json:"unresolved"`
}

type gerritSSHSubmitRecord struct {
	Status string `json:"status"`
	Labels []struct {
		Label  string `json:"label"`
		Status string `json:"status"`
	} `json:"labels"`
}

type gerritSSHPage struct {
	changes []gerritSSHChange
	more    *bool
}

const sshOutputLimit = 24 * 1024 * 1024

type sshOutput struct {
	buf      bytes.Buffer
	cancel   context.CancelFunc
	overflow bool
}

func (out *sshOutput) Write(p []byte) (int, error) {
	if len(p) > sshOutputLimit-out.buf.Len() {
		out.overflow = true
		out.cancel()
		return 0, errors.New("Gerrit SSH response is too large")
	}
	return out.buf.Write(p)
}

// SSH sends a command line to the remote server rather than forwarding argv.
// Put the entire search query in one shell word, including literal apostrophes.
func sshQuote(word string) string {
	return "'" + strings.ReplaceAll(word, "'", "'\\''") + "'"
}

func (a *adapter) gerritSSHQuery(ctx context.Context, query string, offset int, detail bool) (gerritSSHPage, error) {
	command := "gerrit query --format=JSON --start " + strconv.Itoa(offset) + " --all-reviewers"
	if detail {
		command += " --current-patch-set --all-approvals --comments --submit-records"
	}
	command += " " + sshQuote(query)
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	process := exec.CommandContext(ctx, a.executable, "-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10",
		"-o", "StrictHostKeyChecking=yes", "-o", "UpdateHostKeys=no", "-o", "ForwardAgent=no",
		"-o", "ClearAllForwardings=yes", "--", a.sshAlias, command)
	process.WaitDelay = time.Second
	process.Env = gerritSSHEnv()
	stdout := sshOutput{cancel: cancel}
	process.Stdout = &stdout
	process.Stderr = io.Discard
	err := process.Run()
	switch {
	case stdout.overflow:
		return gerritSSHPage{}, errors.New("Gerrit SSH response is too large")
	case errors.Is(ctx.Err(), context.Canceled):
		return gerritSSHPage{}, context.Canceled
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return gerritSSHPage{}, errors.New("Gerrit SSH query timed out")
	case err != nil:
		return gerritSSHPage{}, errors.New("Gerrit SSH query failed")
	}
	return readGerritSSHPage(stdout.buf.Bytes())
}

func gerritSSHEnv() []string {
	// Preserve local alias resolution and agent access without inheriting service credentials.
	allowed := []string{"PATH", "HOME", "USER", "LOGNAME", "SSH_AUTH_SOCK", "USERPROFILE", "SystemRoot", "WINDIR",
		"LANG", "LC_ALL", "LC_CTYPE", "XDG_RUNTIME_DIR", "TMPDIR", "TEMP", "TMP"}
	env := make([]string, 0, len(allowed))
	for _, name := range allowed {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func readGerritSSHPage(raw []byte) (gerritSSHPage, error) {
	var page gerritSSHPage
	statsSeen := false
	lines := bufio.NewScanner(bytes.NewReader(raw))
	lines.Buffer(make([]byte, 64*1024), sshOutputLimit)
	for lines.Scan() {
		line := bytes.TrimSpace(lines.Bytes())
		if len(line) == 0 {
			continue
		}
		if statsSeen {
			return gerritSSHPage{}, errors.New("Gerrit SSH returned records after page statistics")
		}
		var row struct {
			gerritSSHChange
			Type        string `json:"type"`
			RowCount    *int   `json:"rowCount"`
			MoreChanges *bool  `json:"moreChanges"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			return gerritSSHPage{}, fmt.Errorf("Gerrit SSH returned %w", errInvalidSourceJSON)
		}
		switch row.Type {
		case "stats":
			statsSeen = true
			if row.RowCount == nil || *row.RowCount != len(page.changes) {
				return gerritSSHPage{}, errors.New("Gerrit SSH page statistics did not match its changes")
			}
			page.more = row.MoreChanges
		case "", "change":
			if row.Number <= 0 || len(page.changes) == pageSize {
				return gerritSSHPage{}, errors.New("Gerrit SSH returned an invalid change or exceeded the page limit")
			}
			page.changes = append(page.changes, row.gerritSSHChange)
		default:
			return gerritSSHPage{}, errors.New("Gerrit SSH query reported an error or an unexpected record type")
		}
	}
	if lines.Err() != nil || !statsSeen || len(page.changes) == 0 && page.more != nil && *page.more {
		return gerritSSHPage{}, errors.New("Gerrit SSH returned an incomplete page")
	}
	return page, nil
}

func (c gerritSSHChange) change() gerritChange {
	change := gerritChange{BrowserURI: c.URL, Number: int64(c.Number), Project: c.Project, Branch: c.Branch, ChangeID: c.ID,
		Subject: c.Subject, Status: c.Status, Owner: c.Owner, WorkInProgress: c.WorkInProgress, Mergeable: c.Mergeable}
	if updated := c.updatedAt(); !updated.IsZero() {
		change.Updated = updated.Format(time.RFC3339)
	}
	var created sshInteger
	if len(c.Created) > 0 && json.Unmarshal(c.Created, &created) == nil && created > 0 {
		change.Created = optionalDate(time.Unix(int64(created), 0).UTC().Format(time.RFC3339))
	}
	if c.CurrentPatchSet != nil {
		change.CurrentRevision = c.CurrentPatchSet.Revision
	}
	return change
}

func (c gerritSSHChange) updatedAt() time.Time {
	if c.Updated <= 0 {
		return time.Time{}
	}
	return time.Unix(int64(c.Updated), 0).UTC()
}

func (c gerritSSHChange) currentPatchset() int64 {
	patch := c.CurrentPatchSet
	if patch == nil || strings.TrimSpace(patch.Revision) == "" || patch.Number <= 0 ||
		!gerritPatchRefMatches(patch.Ref, int64(c.Number), int64(patch.Number)) {
		return 0
	}
	return int64(patch.Number)
}

// A second view of the current patch set can invalidate the current detail.
// Approvals from that view never provide substitute merge evidence.
func (c gerritSSHChange) currentPatchsetMatchesListed(submitted time.Time) bool {
	patch := c.CurrentPatchSet
	for _, listed := range c.PatchSets {
		if listed.Number != patch.Number {
			continue
		}
		if listed.Revision != "" && listed.Revision != patch.Revision ||
			!gerritPatchRefMatches(listed.Ref, int64(c.Number), int64(patch.Number)) {
			return false
		}
		if len(listed.Approvals) == 0 {
			continue
		}
		var approvals []gerritSSHApproval
		if err := json.Unmarshal(listed.Approvals, &approvals); err != nil {
			return false
		}
		if listedSubmit, present := sshSubmitApproval(approvals); present && (listedSubmit.IsZero() || !listedSubmit.Equal(submitted)) {
			return false
		}
	}
	return true
}

func sshSubmitApproval(approvals []gerritSSHApproval) (time.Time, bool) {
	var submitted time.Time
	for _, vote := range approvals {
		if vote.Type != "SUBM" {
			continue
		}
		if !submitted.IsZero() || vote.Value == nil || *vote.Value != 1 || vote.grantedOn <= 0 {
			return time.Time{}, true
		}
		submitted = time.Unix(int64(vote.grantedOn), 0).UTC()
	}
	return submitted, !submitted.IsZero()
}

func (a *adapter) gerritSSHPages(ctx context.Context, query string, validate func(gerritChange) error) ([]gerritChange, error) {
	query += " limit:" + strconv.Itoa(pageSize)
	var rows []gerritChange
	seen := make(map[int64]bool)
	expectedMore := false
	for pageNumber := 0; pageNumber < maxPages; pageNumber++ {
		page, err := a.gerritSSHQuery(ctx, query, len(rows), false)
		if err != nil {
			return nil, err
		}
		if len(page.changes) == 0 && expectedMore {
			return nil, errors.New("Gerrit SSH ended pagination before the advertised next page")
		}
		for _, row := range page.changes {
			item := row.change()
			if err := validate(item); err != nil {
				return nil, err
			}
			number := item.Number
			if seen[number] {
				return nil, errors.New("Gerrit SSH pagination returned a duplicate change")
			}
			seen[number] = true
			rows = append(rows, item)
		}
		if len(page.changes) == 0 || page.more != nil && !*page.more {
			return rows, nil
		}
		expectedMore = page.more != nil && *page.more
	}
	return nil, errors.New("Gerrit SSH pagination exceeded the page limit")
}

func (a *adapter) fetchGerritSSH(ctx context.Context, ref reviewRef) (externalSnapshot, error) {
	page, err := a.gerritSSHQuery(ctx, "change:"+strconv.FormatInt(ref.number, 10)+" limit:2", 0, true)
	if err != nil {
		return externalSnapshot{}, err
	}
	if len(page.changes) != 1 || page.more != nil && *page.more {
		return externalSnapshot{}, errors.New("Gerrit SSH did not confirm the requested change identity")
	}
	row := page.changes[0]
	change := row.change()
	authoritative, err := a.gerritDetailRef(change, ref)
	if err != nil {
		return externalSnapshot{}, err
	}
	fields := change.detailFields(authoritative, "ssh")
	sourceConfirmed := a.gerritSSHSourceAgrees(change)
	var submitted time.Time
	var identityConfirmed bool
	if patchset := row.currentPatchset(); patchset > 0 {
		fields["patchset"] = patchset
		patch := row.CurrentPatchSet
		if len(patch.Parents) == 1 && patch.Parents[0] != "" {
			fields["base_revision"] = patch.Parents[0]
		}
		var hasSubmit bool
		if patch.Approvals != nil {
			submitted, hasSubmit = sshSubmitApproval(*patch.Approvals)
		}
		identityConfirmed = change.hasCompleteIdentity() && (sourceConfirmed || change.BrowserURI == "") &&
			(!hasSubmit || !submitted.IsZero()) && row.currentPatchsetMatchesListed(submitted)
	}
	identityConfirmed, err = change.confirmMergeBranch(fields, ref, identityConfirmed)
	if err != nil {
		return externalSnapshot{}, err
	}
	if !sourceConfirmed {
		// Detail can still be displayed without a URL. Only the SSH response's
		// own link can bind this read to the configured instance for a receipt.
		delete(fields, "gerrit_evidence_branch")
		identityConfirmed = false
	}
	if identityConfirmed && ref.needsGerritMergeEvidence && change.hasConsistentMergeTime(submitted) &&
		a.gerritSSHConfirmsMergeSecond(ctx, change, *row.CurrentPatchSet, submitted) {
		setGerritMergeEvidence(fields, submitted, "ssh_submit_approval")
	}
	a.setGerritOwner(fields, change.Owner)
	// Gerrit emits wip for work-in-progress changes and omits it when false.
	draft := change.Status == "DRAFT" || row.WorkInProgress != nil && *row.WorkInProgress
	fields["draft"] = draft
	change.Submittable = sshSubmittable(row.SubmitRecords)
	setGerritSubmission(fields, change, draft, row.Mergeable)
	if len(row.SubmitRecords) > 0 {
		fields["submit_records"] = row.SubmitRecords
	}
	fields["review_assignment_account"] = a.user
	assignment, assignmentCoverage := a.sshReviewAssignment(ctx, change.Number)
	fields["review_assignment"] = assignment
	fields["review_assignment_coverage"] = assignmentCoverage
	fields["review"] = "unknown"
	if row.AllReviewers != nil {
		// --all-reviewers combines REVIEWER and CC; expose it without assigning roles.
		fields["gerrit_participants"] = *row.AllReviewers
		if len(*row.AllReviewers) == 0 {
			fields["review"] = "not_requested"
		}
	}
	if assignment == "assigned" {
		fields["review"] = "pending"
	}
	feedback, voteCoverage := a.sshVotes(row, fields)
	fields["gerrit_vote_coverage"] = "partial"
	if voteCoverage {
		fields["gerrit_vote_coverage"] = "complete"
	}
	comments, identified, commentCoverage := sshComments(row)
	fields["comments"] = comments
	feedback = append(feedback, a.gerritFeedback(change, identified)...)
	if sshReviewApproved(row.SubmitRecords) {
		fields["review"] = "approved"
	} else if len(feedback) > 0 {
		fields["review"] = "feedback"
	}
	fields["feedback"] = sortedSSHFeedback(feedback)
	fields["feedback_coverage"] = "partial"
	if voteCoverage && commentCoverage {
		fields["feedback_coverage"] = "complete"
	}
	return externalSnapshot{ref: authoritative, updatedAt: row.updatedAt(), fields: fields, gerritIdentityConfirmed: identityConfirmed}, nil
}

func (a *adapter) gerritSSHConfirmsMergeSecond(ctx context.Context, change gerritChange, detailPatch gerritSSHPatchSet, submitted time.Time) bool {
	// Gerrit indexes the NoteDb submission commit and includes both bounds.
	// Match the one second reported by SUBM using the index's millisecond precision.
	start := submitted.UTC().Truncate(time.Second)
	end := start.Add(time.Second - time.Millisecond)
	query := fmt.Sprintf("change:%d is:merged mergedafter:%q mergedbefore:%q limit:2",
		change.Number, start.Format("2006-01-02 15:04:05 -0700"), end.Format("2006-01-02 15:04:05.000 -0700"))
	page, err := a.gerritSSHQuery(ctx, query, 0, false)
	if err != nil || len(page.changes) != 1 || page.more != nil && *page.more {
		return false
	}
	row := page.changes[0]
	if patch := row.CurrentPatchSet; patch != nil &&
		(patch.Number != 0 && patch.Number != detailPatch.Number ||
			patch.Revision != "" && patch.Revision != detailPatch.Revision ||
			!gerritPatchRefMatches(patch.Ref, change.Number, int64(detailPatch.Number))) {
		return false
	}
	match := row.change()
	return match.Status == "MERGED" && match.Number == change.Number && match.Project == change.Project &&
		match.Branch == change.Branch && match.ChangeID == change.ChangeID && a.gerritSSHSourceAgrees(match)
}

func (a *adapter) sshReviewAssignment(ctx context.Context, number int64) (assignment, coverage string) {
	if a.user == "" {
		return "unknown", "account_unconfigured"
	}
	predicate := "change:" + strconv.FormatInt(number, 10) + " reviewer:" + strconv.Quote(a.user) + " limit:2"
	page, err := a.gerritSSHQuery(ctx, predicate, 0, false)
	if err != nil || page.more != nil && *page.more || len(page.changes) > 1 {
		return "unknown", "unavailable"
	}
	if len(page.changes) == 0 {
		return "not_assigned", "complete"
	}
	if int64(page.changes[0].Number) != number {
		return "unknown", "unavailable"
	}
	return "assigned", "complete"
}

func sshSubmittable(records []gerritSSHSubmitRecord) *bool {
	if len(records) == 0 {
		return nil
	}
	ok := true
	for _, record := range records {
		switch record.Status {
		case "OK":
		case "NOT_READY", "CLOSED":
			ok = false
			return &ok
		default:
			return nil
		}
	}
	return &ok
}

func sshReviewApproved(records []gerritSSHSubmitRecord) bool {
	var approved bool
	for _, record := range records {
		for _, label := range record.Labels {
			if label.Label != "Code-Review" {
				continue
			}
			switch label.Status {
			case "OK":
				approved = true
			case "NEED", "REJECT", "IMPOSSIBLE":
				return false
			}
		}
	}
	return approved
}

func sameGerritActor(actor gerritAccount, owner *gerritAccount) bool {
	if owner == nil {
		return false
	}
	if actor.ID != 0 && owner.ID != 0 {
		return actor.ID == owner.ID
	}
	if actor.Username != "" && owner.Username != "" {
		return strings.EqualFold(actor.Username, owner.Username)
	}
	return actor.Email != "" && owner.Email != "" && strings.EqualFold(actor.Email, owner.Email)
}

func (a *adapter) sshVotes(row gerritSSHChange, fields map[string]any) ([]map[string]any, bool) {
	feedback := make([]map[string]any, 0)
	patch := row.CurrentPatchSet
	if patch == nil {
		return feedback, false
	}
	if patch.Approvals == nil {
		return feedback, false
	}
	votes := make(map[string][]gerritSSHApproval)
	ci := ""
	complete := true
	for _, vote := range *patch.Approvals {
		if vote.Type == "" || vote.Value == nil {
			complete = false
			continue
		}
		votes[vote.Type] = append(votes[vote.Type], vote)
		if vote.Type == "Verified" {
			if *vote.Value < 0 {
				ci = "failed"
			} else if *vote.Value > 0 && ci == "" {
				ci = "passed"
			}
			continue
		}
		if *vote.Value < 0 && !a.ignoreGerritActor(vote.By, row.Owner) && !sameGerritActor(vote.By, row.Owner) {
			if actor := gerritActorID(vote.By); actor != "" {
				feedback = append(feedback, map[string]any{"key": "gerrit:vote:" + vote.Type + ":" + actor,
					"kind": "vote", "label": vote.Type, "actor": actor, "value": int64(*vote.Value)})
			} else {
				complete = false
			}
		}
	}
	fields["external_labels"] = votes
	if ci != "" && patch.Revision != "" {
		fields["ci"] = map[string]any{"status": ci, "revision": patch.Revision, "label": "Verified"}
	} else if complete && patch.Revision != "" {
		fields["ci"] = map[string]any{"status": "unknown", "revision": patch.Revision, "label": "Verified"}
	}
	return feedback, complete
}

func sshComments(row gerritSSHChange) (map[string][]gerritComment, map[string][]gerritComment, bool) {
	comments := make(map[string][]gerritComment)
	identified := make(map[string][]gerritComment)
	patchset := int(row.currentPatchset())
	// Stock Gerrit can omit empty collections. Their absence doesn't prove that
	// an earlier known thread has disappeared, so keep coverage partial.
	complete := row.Comments != nil && patchset > 0 && row.CurrentPatchSet.Comments != nil
	seen := make(map[string]bool)
	appendNotes := func(notes []gerritSSHComment, patchset int) {
		for _, note := range notes {
			author := note.Reviewer
			if gerritActorID(author) == "" && note.Author != (gerritAccount{}) {
				author = note.Author
			}
			id := note.ID
			if id == "" {
				id = note.UUID
			}
			if id != "" && seen[id] {
				continue
			}
			if strings.TrimSpace(note.Message) == "" {
				complete = false
				continue
			}
			if id != "" {
				seen[id] = true
			}
			if sameGerritActor(author, row.Owner) {
				// Retain owner replies for thread resolution without turning them into external feedback.
				note.Tag = "autogenerated:owner"
			}
			comment := gerritComment{ID: id, Author: author, Message: note.Message,
				Tag: note.Tag, Patchset: patchset, Line: note.Line, InReplyTo: note.InReplyTo, Unresolved: note.Unresolved}
			if note.Timestamp > 0 {
				comment.Updated = timestamp(time.Unix(int64(note.Timestamp), 0))
			}
			comments[note.File] = append(comments[note.File], comment)
			if id == "" || comment.Updated == "" || gerritActorID(author) == "" {
				complete = false
				continue
			}
			if note.File != "" && (patchset == 0 || note.Unresolved == nil) {
				complete = false
			}
			identified[note.File] = append(identified[note.File], comment)
		}
	}
	if row.CurrentPatchSet != nil && row.CurrentPatchSet.Comments != nil {
		appendNotes(*row.CurrentPatchSet.Comments, patchset)
	}
	if row.Comments != nil {
		appendNotes(*row.Comments, 0)
	}
	return comments, identified, complete
}

func sortedSSHFeedback(feedback []map[string]any) []map[string]any {
	sort.Slice(feedback, func(i, j int) bool { return feedback[i]["key"].(string) < feedback[j]["key"].(string) })
	return feedback
}
