package pureengine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

type learningProjection struct {
	views    map[ObjectRef]LearningView
	versions map[VersionRef]LearningView // exact revision lookup
}

func computeLearningSemanticRevision(ref VersionRef, m *LearningMaterialPayload, stale bool, contributors []string) string {
	type operative struct {
		SpaceID      string   `json:"spaceId"`
		ObjectID     string   `json:"objectId"`
		Version      string   `json:"version"`
		Title        string   `json:"title"`
		Summary      string   `json:"summary,omitempty"`
		Body         string   `json:"body"`
		Kind         string   `json:"kind,omitempty"`
		Areas        []string `json:"areas,omitempty"`
		Repo         string   `json:"repo,omitempty"`
		Key          string   `json:"key,omitempty"`
		ProjectID    string   `json:"projectId,omitempty"`
		Stale        bool     `json:"stale"`
		Contributors []string `json:"contributors,omitempty"`
	}
	op := operative{
		SpaceID:      ref.SpaceID,
		ObjectID:     ref.ObjectID,
		Version:      ref.Version,
		Stale:        stale,
		Contributors: CanonicalizeAreas(contributors),
	}
	if m != nil {
		op.Title = m.Title
		op.Summary = m.Summary
		op.Body = m.Body
		op.Kind = m.Kind
		op.Areas = CanonicalizeAreas(m.Areas)
		op.Repo = m.Repo
		op.Key = m.Key
		op.ProjectID = m.ProjectID
	}
	raw, _ := json.Marshal(op)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// projectLearnings derives Learning applicability, flat write-time contributors
// + /history editors checks against current authors, and exact revision views.
func projectLearnings(
	facts projectionFacts,
	extrinsic ExtrinsicInputs,
	ownership map[string]*ownershipInternal,
) learningProjection {
	out := learningProjection{
		views:    make(map[ObjectRef]LearningView),
		versions: make(map[VersionRef]LearningView),
	}

	matsByRef := make(map[ObjectRef][]FactEntry)
	refSet := make(map[ObjectRef]bool)

	for _, e := range facts.entries {
		if e.Fact.Key.Kind != FactLearningMaterial {
			continue
		}
		sp := e.Fact.Key.SpaceID
		acc, readable := extrinsic.ReadableSpaces[sp]
		if !readable || !acc.CanRead || acc.GrantRevoked {
			continue
		}
		ref := ObjectRef{SpaceID: sp, ObjectID: e.Fact.Key.ObjectID}
		refSet[ref] = true
		matsByRef[ref] = append(matsByRef[ref], e)
	}

	refs := make([]ObjectRef, 0, len(refSet))
	for r := range refSet {
		refs = append(refs, r)
	}
	slices.SortFunc(refs, compareObjectRef)

	for _, ref := range refs {
		sp := ref.SpaceID
		oi := ownership[sp]
		objKey := sp + "/" + ref.ObjectID

		historyIncomplete := !isHistoryComplete(extrinsic.Verification, sp, objKey) ||
			extrinsic.Verification.SnapshotTruncated[sp]
		budgetExhausted := isBudgetExhausted(extrinsic.Verification, sp, objKey)

		parents := make(map[string][]string)
		matByVer := make(map[string]*LearningMaterialPayload)
		hasDisputed := false
		var opVers, allVers, contributors []string

		for _, e := range matsByRef[ref] {
			if facts.disputedKeys[e.Fact.Key] {
				hasDisputed = true
			}
			ver := e.Fact.Key.Version
			allVers = append(allVers, ver)
			parents[ver] = append([]string(nil), e.Fact.ParentVersions...)
			if e.Fact.LearningMaterial != nil {
				matByVer[ver] = e.Fact.LearningMaterial
				if !e.Fact.LearningMaterial.NonOperativeOnly {
					opVers = append(opVers, ver)
					if e.Fact.Signer != "" {
						contributors = append(contributors, e.Fact.Signer)
					}
					contributors = append(contributors, e.Fact.LearningMaterial.OriginContributors...)
				}
			}
		}

		anc := computeAncestors(parents)
		var latestVer string
		var latestMat *LearningMaterialPayload
		if opHeads := findDAGHeads(opVers, anc); len(opHeads) > 0 {
			latestVer = opHeads[len(opHeads)-1]
			latestMat = matByVer[latestVer]
		} else if allHeads := findDAGHeads(allVers, anc); len(allHeads) > 0 {
			latestVer = allHeads[len(allHeads)-1]
			latestMat = matByVer[latestVer]
		}

		stale := false
		if latestMat != nil {
			stale = latestMat.Stale
		}
		contributors = CanonicalizeAreas(contributors)

		// Compute applicability in strict order: withheld > unknown > historical > current.
		app := ApplicabilityCurrent
		reason := ""
		authorExcluded := false

		if hasDisputed {
			app = CombineApplicability(app, ApplicabilityWithheld)
			reason = "disputed_learning_or_merge_evidence"
		}
		if oi == nil || oi.state.Status == ApplicabilityUnknown {
			app = CombineApplicability(app, ApplicabilityUnknown)
			if reason == "" {
				reason = "space_ownership_unknown"
			}
		} else if oi.state.Status == ApplicabilityWithheld {
			app = CombineApplicability(app, ApplicabilityWithheld)
			reason = oi.state.Reason
		}
		if historyIncomplete || budgetExhausted {
			app = CombineApplicability(app, ApplicabilityUnknown)
			if reason == "" {
				reason = "incomplete_learning_history"
			}
		}

		if oi != nil && oi.state.Status == ApplicabilityCurrent && oi.state.Authors.Mode == ChoiceList {
			if len(contributors) == 0 && !historyIncomplete {
				authorExcluded = true
			}
			for _, c := range contributors {
				if !controlAllowsAccount(oi.state.Authors, c) {
					authorExcluded = true
					break
				}
			}
		}

		if stale {
			app = CombineApplicability(app, ApplicabilityHistorical)
			if reason == "" {
				reason = "stale"
			}
		}
		if authorExcluded && app == ApplicabilityCurrent {
			reason = "author_excluded"
		}

		latestVersionRef := VersionRef{SpaceID: sp, ObjectID: ref.ObjectID, Version: latestVer}
		lv := LearningView{
			Ref:              latestVersionRef,
			Stale:            stale,
			Applicability:    app,
			AuthorExcluded:   authorExcluded,
			Contributors:     contributors,
			Reason:           reason,
			SemanticRevision: computeLearningSemanticRevision(latestVersionRef, latestMat, stale, contributors),
		}
		if latestMat != nil {
			lv.CreatedAt = latestMat.CreatedAt
			lv.Title = latestMat.Title
			lv.Summary = latestMat.Summary
			lv.Body = latestMat.Body
			lv.Kind = latestMat.Kind
			lv.Key = latestMat.Key
			lv.ProjectID = latestMat.ProjectID
			lv.Repo = latestMat.Repo
			lv.Areas = CanonicalizeAreas(latestMat.Areas)
		}
		out.views[ref] = lv
		out.versions[latestVersionRef] = lv

		for _, ver := range allVers {
			if ver == latestVer {
				continue
			}
			oldRef := VersionRef{SpaceID: sp, ObjectID: ref.ObjectID, Version: ver}
			oldMat := matByVer[ver]
			oldApp := CombineApplicability(app, ApplicabilityHistorical)
			oldView := lv
			oldView.Ref = oldRef
			oldView.Applicability = oldApp
			if oldApp == ApplicabilityHistorical {
				oldView.Reason = "superseded_revision"
			}
			if oldMat != nil {
				oldView.Title = oldMat.Title
				oldView.Summary = oldMat.Summary
				oldView.Body = oldMat.Body
				oldView.Kind = oldMat.Kind
				oldView.Key = oldMat.Key
			}
			out.versions[oldRef] = oldView
		}
	}

	return out
}
