package multiagent

import (
	"fmt"
	"slices"

	"github.com/kart-io/goagent/builder"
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
	// HandoffEscalated indicates routing stopped due to a cycle or MaxHops
	// exhaustion and must be handed to a human or higher authority.
	HandoffEscalated HandoffStatus = "escalated"
)

var (
	// ErrHandoffDenied is returned when ToRole is not in FromRole's CanHandoffTo whitelist.
	ErrHandoffDenied = agentErrors.New(agentErrors.CodeAccessDenied, "handoff target not allowed").WithComponent("multiagent")
	// ErrHandoffEscalated is returned when a handoff cycle or MaxHops limit
	// triggers escalation instead of ordinary failure.
	ErrHandoffEscalated = agentErrors.New(agentErrors.CodeExecutionLimit, "handoff escalated").WithComponent("multiagent")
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
// narrowed authority scope, and loop/hop guards without leaking raw parent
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
	MaxHops          int                       `json:"max_hops,omitzero"`
	Status           HandoffStatus             `json:"status,omitempty"`
	EscalationReason string                    `json:"escalation_reason,omitempty"`
}

// Clone returns an independent deep copy of the handoff packet.
func (p HandoffPacket) Clone() HandoffPacket {
	out := p
	out.Goal.NonGoals = slices.Clone(p.Goal.NonGoals)
	out.Goal.HardConstraints = slices.Clone(p.Goal.HardConstraints)
	out.Goal.AcceptanceCriteria = slices.Clone(p.Goal.AcceptanceCriteria)
	out.Goal.RequiredWrites = slices.Clone(p.Goal.RequiredWrites)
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

// RolePolicy declares handoff routing permissions and default authority scope
// for one role.
type RolePolicy struct {
	Name         string
	CanHandoffTo []string
	Scope        interfaces.AuthorityScope
}

// RouteHandoff validates a handoff transition against role policies and hop
// guards:
//   - ToRole must be listed in FromRole's CanHandoffTo whitelist (otherwise ErrHandoffDenied).
//   - If ToRole is already in Visited (cycle, e.g. A->B->A) or MaxHops > 0 and
//     len(Visited) >= MaxHops, routing stops with Status=HandoffEscalated and
//     ErrHandoffEscalated instead of forwarding.
//   - Otherwise FromRole is recorded in Visited (if not already present),
//     Status is set to HandoffPending, and the updated packet is returned.
func RouteHandoff(pkt HandoffPacket, policies map[string]RolePolicy) (HandoffPacket, error) {
	out := pkt.Clone()
	if out.FromRole == "" || out.ToRole == "" {
		return out, agentErrors.NewInvalidInputError("multiagent", "route_handoff", "HandoffPacket 需要非空的 FromRole 与 ToRole")
	}
	policy, ok := policies[out.FromRole]
	if !ok || !slices.Contains(policy.CanHandoffTo, out.ToRole) {
		return out, fmt.Errorf("%w: %s -> %s", ErrHandoffDenied, out.FromRole, out.ToRole)
	}
	visited := slices.Clone(out.Visited)
	if !slices.Contains(visited, out.FromRole) {
		visited = append(visited, out.FromRole)
	}
	if slices.Contains(visited, out.ToRole) {
		out.Visited = visited
		out.Status = HandoffEscalated
		out.EscalationReason = fmt.Sprintf("handoff cycle detected: %s already visited", out.ToRole)
		return out, fmt.Errorf("%w: %s", ErrHandoffEscalated, out.EscalationReason)
	}
	if out.MaxHops > 0 && len(visited) >= out.MaxHops {
		out.Visited = visited
		out.Status = HandoffEscalated
		out.EscalationReason = fmt.Sprintf("max hops %d reached", out.MaxHops)
		return out, fmt.Errorf("%w: %s", ErrHandoffEscalated, out.EscalationReason)
	}
	out.Visited = visited
	out.Status = HandoffPending
	out.EscalationReason = ""
	return out, nil
}

// HandoffPacketFromLoopExhausted converts a builder.LoopExhaustedError into a
// structured HandoffPacket for escalation to a human or supervising role.
// Tool attempts are mapped to RejectedPaths, and the stop reason / last failure
// are recorded in OpenQuestions while preserving Goal and DelegatedScope.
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
	} else if err.LastFailure != "" {
		pkt.OpenQuestions = append(pkt.OpenQuestions, err.LastFailure)
		pkt.EscalationReason = err.LastFailure
	} else {
		pkt.EscalationReason = fmt.Sprintf("loop exhausted after %d rounds (%s)", err.Rounds, err.Code)
		pkt.OpenQuestions = append(pkt.OpenQuestions, pkt.EscalationReason)
	}
	return pkt
}
