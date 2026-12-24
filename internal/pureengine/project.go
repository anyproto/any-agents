package pureengine

import (
	"slices"
	"strings"
)

// Project is the full pure projection entry point:
//
//	Project(facts FactSet, extrinsic ExtrinsicInputs) (DerivedState, []EffectRequest)
//
// Guarantees:
//   - Zero I/O, zero wall-clock reads (time.Now), zero map-iteration nondeterminism,
//     and zero arrival-order branching.
//   - Identical FactSets and ExtrinsicInputs always yield byte-identical DerivedState
//     and EffectRequests regardless of fact insertion order or duplicates.
func Project(facts FactSet, extrinsic ExtrinsicInputs) (DerivedState, []EffectRequest) {
	return project(facts, extrinsic, false)
}

// ProjectForPrompt computes the same ownership, revision applicability and
// withdrawal notices as Project. Prompt callers need neither rendered startup
// digests nor the effects and accounting of a full projection.
func ProjectForPrompt(facts FactSet, extrinsic ExtrinsicInputs) DerivedState {
	state, _ := project(facts, extrinsic, true)
	return state
}

// All stages of one projection read the same canonical order and disputes.
// This snapshot lives only for the call, so adding facts between projections
// cannot reuse earlier ordering or dispute information.
type projectionFacts struct {
	entries      []FactEntry
	disputedKeys map[FactKey]bool
}

func project(fs FactSet, extrinsic ExtrinsicInputs, forPrompt bool) (DerivedState, []EffectRequest) {
	disputed := fs.DisputedKeys()
	facts := projectionFacts{
		entries:      fs.SortedEntries(),
		disputedKeys: make(map[FactKey]bool, len(disputed)),
	}
	for _, k := range disputed {
		facts.disputedKeys[k] = true
	}

	// 1. Space ownership terms, trusted reviewers/authors lists, and confirmed repo bindings.
	ownershipMap, routing, ownerPending := projectOwnership(facts, extrinsic)

	spacesOut := make(map[string]SpaceOwnershipState, len(ownershipMap))
	for sp, oi := range ownershipMap {
		spacesOut[sp] = oi.state
	}

	// 2. Decisions: subjects, root assignments, malformed links/cycles, Stage+Commit & legacy
	//    verification, heads before author filtering, and legacy status repair intents.
	decProj := projectDecisions(facts, extrinsic, ownershipMap)

	// 3. Learnings: flat write-time contributors + /history editors, stale flag.
	learnProj := projectLearnings(facts, extrinsic, ownershipMap)

	if forPrompt {
		state := DerivedState{
			Spaces:        spacesOut,
			Decisions:     decProj.views,
			Learnings:     learnProj.views,
			DefaultDigest: DigestResult{DisabledByLocalStore: extrinsic.Verification.LocalStoreDisabled},
		}
		if len(extrinsic.Conversations) > 0 {
			ec := newEvalContext(extrinsic, decProj, learnProj)
			state.Conversations, _ = projectConversations(extrinsic, decProj, learnProj, ec, false)
		}
		return state, nil
	}

	// 4. Unified revision applicability evaluation (Decisions, Learnings, access check first).
	ec := newEvalContext(extrinsic, decProj, learnProj)
	queryResults := ec.evaluateQueries()

	// 5. Cache-stable default digest & per-conversation one-time withdrawal notices.
	defaultDigest := buildDigest(extrinsic, decProj, learnProj, extrinsic.DefaultDigestMaxItems, extrinsic.DefaultDigestBudgetTokens)
	convOut, convEffects := projectConversations(extrinsic, decProj, learnProj, ec, true)

	// Combine pending items and effect requests deterministically.
	var allPending []PendingItem
	allPending = append(allPending, ownerPending...)
	allPending = append(allPending, decProj.pending...)
	slices.SortFunc(allPending, func(a, b PendingItem) int {
		if c := strings.Compare(a.ID, b.ID); c != 0 {
			return c
		}
		return strings.Compare(string(a.Kind), string(b.Kind))
	})
	allPending = dedupPending(allPending)

	var allEffects []EffectRequest
	allEffects = append(allEffects, decProj.effects...)
	allEffects = append(allEffects, convEffects...)
	slices.SortFunc(allEffects, func(a, b EffectRequest) int {
		return strings.Compare(a.ID, b.ID)
	})

	state := DerivedState{
		DisputedFactKeys: disputed,
		Spaces:           spacesOut,
		Routing:          routing,
		Decisions:        decProj.views,
		Subjects:         decProj.subjects,
		Learnings:        learnProj.views,
		Queries:          queryResults,
		DefaultDigest:    defaultDigest,
		Conversations:    convOut,
		Pending:          allPending,
		Warnings:         decProj.warnings,
	}

	return state, allEffects
}
