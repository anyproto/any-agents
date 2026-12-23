package pureengine

import (
	"slices"
	"strings"
)

type evalContext struct {
	extrinsic ExtrinsicInputs
	decisions decisionProjection
	learnings learningProjection
	memo      map[memoKey]ApplicabilityResult
	active    map[memoKey]bool
}

type memoKey struct {
	ref  VersionRef
	kind string
	use  UseMode
}

func newEvalContext(
	extrinsic ExtrinsicInputs,
	decisions decisionProjection,
	learnings learningProjection,
) *evalContext {
	return &evalContext{
		extrinsic: extrinsic,
		decisions: decisions,
		learnings: learnings,
		memo:      make(map[memoKey]ApplicabilityResult),
		active:    make(map[memoKey]bool),
	}
}

// evaluateQueries evaluates all explicit ApplicabilityQuery entries in ExtrinsicInputs.
func (ec *evalContext) evaluateQueries() map[string]ApplicabilityResult {
	if len(ec.extrinsic.Queries) == 0 {
		return nil
	}
	out := make(map[string]ApplicabilityResult, len(ec.extrinsic.Queries))
	queries := make([]ApplicabilityQuery, len(ec.extrinsic.Queries))
	copy(queries, ec.extrinsic.Queries)
	slices.SortFunc(queries, func(a, b ApplicabilityQuery) int {
		return strings.Compare(a.QueryID, b.QueryID)
	})
	for _, q := range queries {
		res := ec.eval(q)
		res.QueryID = q.QueryID
		out[q.QueryID] = res
	}
	return out
}

func (ec *evalContext) hasReadAccess(spaceID string) bool {
	acc, ok := ec.extrinsic.ReadableSpaces[spaceID]
	return ok && acc.CanRead && !acc.GrantRevoked
}

func (ec *evalContext) eval(q ApplicabilityQuery) ApplicabilityResult {
	use := q.Use
	if use == "" {
		use = ec.extrinsic.DeclaredUse
		if use == "" {
			use = UseCurrent
		}
	}

	// Check access first. Never disclose title, status, or successor on denied read.
	if !ec.hasReadAccess(q.Ref.SpaceID) {
		return ApplicabilityResult{
			QueryID:       q.QueryID,
			Ref:           q.Ref,
			Use:           use,
			AccessDenied:  true,
			Applicability: ApplicabilityDenied,
			Reason:        "access_denied",
		}
	}

	mk := memoKey{ref: q.Ref, kind: q.Kind, use: use}
	if ec.active[mk] {
		return ApplicabilityResult{
			QueryID:       q.QueryID,
			Ref:           q.Ref,
			Use:           use,
			Applicability: ApplicabilityWithheld,
			Reason:        "dependency_cycle",
		}
	}
	if cached, ok := ec.memo[mk]; ok {
		cached.QueryID = q.QueryID
		return cached
	}

	ec.active[mk] = true
	res := ec.evalUncached(q, use)
	delete(ec.active, mk)
	ec.memo[mk] = res
	return res
}

func (ec *evalContext) evalUncached(q ApplicabilityQuery, use UseMode) ApplicabilityResult {
	switch q.Kind {
	case "decision", "":
		if dv, ok := ec.decisions.views[q.Ref.ObjectRef()]; ok {
			return ec.evalDecision(q, dv, use)
		}
		if q.Kind == "decision" {
			return ApplicabilityResult{Ref: q.Ref, Use: use, Applicability: ApplicabilityUnknown, Reason: "revision_unavailable"}
		}
	}

	if q.Kind == "learning" {
		return ec.evalLearning(q, use)
	}
	if _, ok := ec.learnings.views[q.Ref.ObjectRef()]; ok {
		return ec.evalLearning(q, use)
	}

	return ApplicabilityResult{
		Ref:           q.Ref,
		Use:           use,
		Applicability: ApplicabilityUnknown,
		Reason:        "exact_revision_unavailable",
	}
}

func (ec *evalContext) evalDecision(q ApplicabilityQuery, dv DecisionView, use UseMode) ApplicabilityResult {
	di := ec.decisions.byRef[q.Ref.ObjectRef()]
	if q.Ref.Version == "" {
		return ApplicabilityResult{
			Ref:           q.Ref,
			Use:           use,
			StoredStatus:  string(dv.StoredStatus),
			Applicability: ApplicabilityUnknown,
			Reason:        "exact_revision_required",
		}
	}
	if di != nil {
		if _, exists := di.materialByVer[q.Ref.Version]; !exists {
			return ApplicabilityResult{
				Ref:           q.Ref,
				Use:           use,
				StoredStatus:  string(dv.StoredStatus),
				Applicability: ApplicabilityUnknown,
				Reason:        "exact_revision_unavailable",
			}
		}
	}

	app := dv.Applicability
	reason := dv.Reason
	if dv.AcceptedVersion != "" && q.Ref.Version != dv.AcceptedVersion && app == ApplicabilityCurrent {
		isNonOpDescendant := false
		if di != nil && di.ancestors[q.Ref.Version][dv.AcceptedVersion] {
			m := di.materialByVer[q.Ref.Version]
			accMat := di.materialByVer[dv.AcceptedVersion]
			if m != nil && (m.NonOperativeOnly || (materialFieldsComplete(m) && materialFieldsComplete(accMat) && decisionMaterialEqual(m, accMat))) {
				isNonOpDescendant = true
			}
		}
		if !isNonOpDescendant {
			app = ApplicabilityHistorical
			reason = "older_revision_pinned"
		}
	}

	res := ApplicabilityResult{
		Ref:               q.Ref,
		Use:               use,
		StoredStatus:      string(dv.StoredStatus),
		Applicability:     app,
		AuthorExcluded:    dv.AuthorExcluded,
		SnapshotPermitted: use == UseSnapshot,
		Reason:            reason,
	}
	if dv.WinnerRef != nil && ec.hasReadAccess(dv.WinnerRef.SpaceID) && app == ApplicabilityHistorical {
		if wv, ok := ec.decisions.views[dv.WinnerRef.ObjectRef()]; ok && !wv.AuthorExcluded {
			wCopy := *dv.WinnerRef
			res.WinnerRef = &wCopy
		}
	}
	return res
}

func (ec *evalContext) evalLearning(q ApplicabilityQuery, use UseMode) ApplicabilityResult {
	if q.Ref.Version == "" {
		return ApplicabilityResult{
			Ref:           q.Ref,
			Use:           use,
			Applicability: ApplicabilityUnknown,
			Reason:        "exact_revision_required",
		}
	}
	if lv, ok := ec.learnings.versions[q.Ref]; ok {
		return ApplicabilityResult{
			Ref:               q.Ref,
			Use:               use,
			StoredStatus:      staleStatus(lv.Stale),
			Applicability:     lv.Applicability,
			AuthorExcluded:    lv.AuthorExcluded,
			SnapshotPermitted: use == UseSnapshot,
			Reason:            lv.Reason,
		}
	}
	return ApplicabilityResult{
		Ref:           q.Ref,
		Use:           use,
		Applicability: ApplicabilityUnknown,
		Reason:        "exact_revision_unavailable",
	}
}

func staleStatus(stale bool) string {
	if stale {
		return "stale"
	}
	return "active"
}
