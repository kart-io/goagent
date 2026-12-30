package multiagent

import (
	"fmt"
	"slices"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// HandoffStatus records the lifecycle state of a structured handoff packet.
type HandoffStatus string

const (
	// HandoffPending indicates the packet is ready to be handled by ToRole.
	HandoffPending HandoffStatus = "pending"
	// HandoffCompleted indicates the packet was fulfilled by ToRole.
	HandoffCompleted HandoffStatus = "completed"
	// HandoffEscalated indicates routing stopped due to a cycle and
	// must be handed to a human or higher authority.
	HandoffEscalated HandoffStatus = "escalated"
)

var (
	// ErrHandoffDenied is returned when ToRole is not in FromRole's CanHandoffTo whitelist.
	ErrHandoffDenied = agentErrors.New(agentErrors.KindPermissionDenied, "handoff target not allowed")
	// ErrHandoffEscalated is returned when a handoff cycle triggers
	// escalation instead of ordinary failure.
	ErrHandoffEscalated = agentErrors.New(agentErrors.KindRateLimited, "handoff escalated")
)

// ArtifactRef points to a verifiable artifact produced by an upstream role.
type ArtifactRef struct {
	ID        string `json:"id"`
	URI       string `json:"uri,omitempty"`
	Digest    string `json:"digest,omitempty"`
	MediaType string `json:"media_type,omitempty"`
}

// Decision captures a structured conclusion and its supporting evidence.
type Decision struct {
	What     string        `json:"what"`
	Why      string        `json:"why"`
	Evidence []ArtifactRef `json:"evidence,omitempty"`
}

// HandoffPacket is the typed C4 handoff contract between roles. It carries the
// immutable GoalAnchor, artifacts, decisions, rejected paths, open questions,
// narrowed authority scope, and visited chain without leaking raw parent
// conversation history.
type HandoffPacket struct {
	HandoffID        string                    `json:"handoff_id"`
	Goal             state.GoalAnchor          `json:"goal"`
	FromRole         string                    `json:"from_role"`
	ToRole           string                    `json:"to_role"`
	Artifacts        []ArtifactRef             `json:"artifacts,omitempty"`
	Decisions        []Decision                `json:"decisions,omitempty"`
	RejectedPaths    []string                  `json:"rejected_paths,omitempty"`
	OpenQuestions    []string                  `json:"open_questions,omitempty"`
	DelegatedScope   interfaces.AuthorityScope `json:"delegated_scope,omitzero"`
	AcceptanceChecks []string                  `json:"acceptance_checks,omitempty"`
	NextRequired     []string                  `json:"next_required,omitempty"`
	Visited          []string                  `json:"visited,omitempty"`
	// MaxHops is carried for the host. Nothing in this package enforces it, and
	// HandoffTools clears it; cycles are stopped through the visited chain.
	MaxHops          int           `json:"max_hops,omitzero"`
	Status           HandoffStatus `json:"status,omitempty"`
	EscalationReason string        `json:"escalation_reason,omitempty"`
}

// Clone returns an independent deep copy of the handoff packet.
func (p HandoffPacket) Clone() HandoffPacket {
	out := p
	out.Goal.NonGoals = slices.Clone(p.Goal.NonGoals)
	out.Goal.HardConstraints = slices.Clone(p.Goal.HardConstraints)
	out.Goal.AcceptanceCriteria = slices.Clone(p.Goal.AcceptanceCriteria)
	out.Artifacts = slices.Clone(p.Artifacts)
	if len(p.Decisions) > 0 {
		out.Decisions = make([]Decision, len(p.Decisions))
		for i, d := range p.Decisions {
			d.Evidence = slices.Clone(d.Evidence)
			out.Decisions[i] = d
		}
	}
	out.RejectedPaths = slices.Clone(p.RejectedPaths)
	out.OpenQuestions = slices.Clone(p.OpenQuestions)
	out.DelegatedScope = p.DelegatedScope.Clone()
	out.AcceptanceChecks = slices.Clone(p.AcceptanceChecks)
	out.NextRequired = slices.Clone(p.NextRequired)
	out.Visited = slices.Clone(p.Visited)
	return out
}

// String encodes the handoff packet as JSON so default input serializers
// (which format inputs with fmt.Sprintf) hand structured field names to
// member models instead of raw Go struct syntax.
func (p HandoffPacket) String() string {
	data, err := json.Marshal(p, json.NoEscapeHTML)
	if err != nil {
		return fmt.Sprintf("HandoffPacket(handoff_id=%q, to_role=%q, objective=%q)", p.HandoffID, p.ToRole, p.Goal.Objective)
	}
	return string(data)
}

// HandoffPacketFromLoopExhausted converts a builder.LoopExhaustedError into a
// structured HandoffPacket for escalation to a human or supervising role.
// Tool attempts are mapped to RejectedPaths. EscalationReason is the stop reason,
// or the last failure without one; both are recorded in OpenQuestions while preserving Goal and DelegatedScope.
func HandoffPacketFromLoopExhausted(handoffID, fromRole, toRole string, goal state.GoalAnchor, err *builder.LoopExhaustedError, scope interfaces.AuthorityScope) HandoffPacket {
	pkt := HandoffPacket{
		HandoffID:      handoffID,
		Goal:           goal.Clone(),
		FromRole:       fromRole,
		ToRole:         toRole,
		DelegatedScope: scope.Clone(),
		Status:         HandoffEscalated,
	}
	if err == nil {
		return pkt
	}
	for _, a := range err.Attempts {
		entry := fmt.Sprintf("round %d: %s", a.Round, a.Tool)
		if a.Code != "" {
			entry += fmt.Sprintf(" [%s]", a.Code)
		}
		if a.Args != "" {
			entry += " " + a.Args
		}
		pkt.RejectedPaths = append(pkt.RejectedPaths, entry)
	}
	if err.Reason != "" {
		pkt.OpenQuestions = append(pkt.OpenQuestions, err.Reason)
		pkt.EscalationReason = err.Reason
		if err.LastFailure != "" && err.LastFailure != err.Reason {
			pkt.OpenQuestions = append(pkt.OpenQuestions, err.LastFailure)
		}
	} else if err.LastFailure != "" {
		pkt.OpenQuestions = append(pkt.OpenQuestions, err.LastFailure)
		pkt.EscalationReason = err.LastFailure
	} else {
		pkt.EscalationReason = fmt.Sprintf("loop exhausted after %d rounds (%s)", err.Rounds, err.Code)
		pkt.OpenQuestions = append(pkt.OpenQuestions, pkt.EscalationReason)
	}
	return pkt
}
