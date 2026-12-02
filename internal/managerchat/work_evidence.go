package managerchat

import (
	"context"
	"encoding/json"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const workArtifactPreviewLimit = 4

type cachedMergeCounts struct {
	Total     int `json:"total"`
	Merged    int `json:"merged"`
	Open      int `json:"open"`
	Closed    int `json:"closed"`
	Abandoned int `json:"abandoned"`
	Unknown   int `json:"unknown"`
}

type linkedArtifactCounts struct {
	Total int               `json:"total"`
	SCM   cachedMergeCounts `json:"scm"`
}

func (c *linkedArtifactCounts) add(merge string) {
	c.Total++
	if merge == "" {
		return
	}
	c.SCM.Total++
	switch merge {
	case "merged":
		c.SCM.Merged++
	case "open":
		c.SCM.Open++
	case "closed":
		c.SCM.Closed++
	case "abandoned":
		c.SCM.Abandoned++
	default:
		c.SCM.Unknown++
	}
}

type linkedArtifactFact struct {
	ID              string   `json:"id"`
	Title           string   `json:"title"`
	Kind            string   `json:"kind"`
	URI             string   `json:"uri,omitempty"`
	Relations       []string `json:"relations"`
	PrimaryFollowup bool     `json:"primary_followup,omitempty"`
	Merge           string   `json:"merge,omitempty"`
	MergeSource     string   `json:"merge_source,omitempty"`
	MergeEvidenceAt string   `json:"merge_evidence_at,omitempty"`
}

type linkedWorkArtifactEvidence struct {
	linkedArtifactCounts
	Scope                   string                          `json:"scope"`
	LifecycleBasis          string                          `json:"lifecycle_basis"`
	ByRelation              map[string]linkedArtifactCounts `json:"by_relation"`
	NonRelatedExplicitLinks linkedArtifactCounts            `json:"non_related_explicit_links"`
	PrimaryFollowup         linkedArtifactCounts            `json:"primary_followup"`
	Preview                 []linkedArtifactFact            `json:"preview"`
	PreviewTruncated        bool                            `json:"preview_truncated"`
	OpenPreview             []linkedArtifactFact            `json:"open_preview"`
	OpenPreviewTruncated    bool                            `json:"open_preview_truncated"`
}

func readLinkedWorkArtifacts(ctx context.Context, q factQueries, workID string) (linkedWorkArtifactEvidence, error) {
	result := linkedWorkArtifactEvidence{
		Scope: "visible_linked_artifacts", LifecycleBasis: "cached_scm_observations",
		ByRelation: map[string]linkedArtifactCounts{}, Preview: []linkedArtifactFact{}, OpenPreview: []linkedArtifactFact{},
	}
	rows, err := q.QueryContext(ctx, `WITH linked(id) AS (
		SELECT artifact_id FROM artifact_links WHERE work_id=?1
		UNION SELECT id FROM artifacts WHERE primary_followup_kind='work' AND primary_followup_ref=?1
	), scoped AS MATERIALIZED (
		SELECT a.id,substr(a.title,1,240) title,a.kind,a.uri,a.updated_at,a.observed_at,a.external_updated_at,a.snapshot_json,
			a.primary_followup_kind='work' AND a.primary_followup_ref=?1 AS is_primary,
			a.kind IN ('gitlab_mr','gerrit_change') AS is_scm,
			`+platform.SCMEffectiveMergeSQL("a")+` AS merge_state,
			`+platform.SCMEffectiveMergeSourceSQL("a")+` AS merge_source
		FROM linked JOIN artifacts a USING(id) WHERE a.hidden=0
	)
	SELECT a.id,a.title,a.kind,a.uri,a.is_primary,CASE WHEN a.is_scm THEN a.merge_state ELSE '' END,
		CASE WHEN a.is_scm THEN a.merge_source ELSE '' END,
		coalesce(CASE WHEN a.is_scm THEN CASE a.merge_source
			WHEN 'discovery' THEN json_extract(a.snapshot_json,'$.discovered_merge_updated_at')
			WHEN 'detail' THEN coalesce(nullif(a.external_updated_at,''),a.observed_at) END END,''),
		(SELECT json_group_array(relation) FROM (SELECT relation FROM artifact_links
			WHERE work_id=?1 AND artifact_id=a.id ORDER BY relation))
	FROM scoped a ORDER BY a.updated_at DESC,a.id DESC`, workID)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var artifact linkedArtifactFact
		var relations string
		if err := rows.Scan(&artifact.ID, &artifact.Title, &artifact.Kind, &artifact.URI, &artifact.PrimaryFollowup,
			&artifact.Merge, &artifact.MergeSource, &artifact.MergeEvidenceAt, &relations); err != nil {
			return result, err
		}
		if err := json.Unmarshal([]byte(relations), &artifact.Relations); err != nil {
			return result, err
		}
		result.add(artifact.Merge)
		hasNonRelatedLink := false
		for _, relation := range artifact.Relations {
			count := result.ByRelation[relation]
			count.add(artifact.Merge)
			result.ByRelation[relation] = count
			hasNonRelatedLink = hasNonRelatedLink || relation != "related"
		}
		if hasNonRelatedLink {
			result.NonRelatedExplicitLinks.add(artifact.Merge)
		}
		if artifact.PrimaryFollowup {
			result.PrimaryFollowup.add(artifact.Merge)
		}
		preview := len(result.Preview) < workArtifactPreviewLimit
		openPreview := artifact.Merge == "open" && len(result.OpenPreview) < workArtifactPreviewLimit
		if !preview && !openPreview {
			continue
		}
		artifact.URI = safeArtifactURI(artifact.URI)
		if preview {
			result.Preview = append(result.Preview, artifact)
		}
		if openPreview {
			result.OpenPreview = append(result.OpenPreview, artifact)
		}
	}
	result.PreviewTruncated = result.Total > len(result.Preview)
	result.OpenPreviewTruncated = result.SCM.Open > len(result.OpenPreview)
	return result, rows.Err()
}
