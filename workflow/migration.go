package workflow

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
)

// MigrationKind distinguishes compatible micro-tweaks from breaking topology
// or state-schema upgrades.
type MigrationKind string

const (
	// MigrationCompatible marks non-structural changes (such as prompt wording
	// edits, threshold relaxations, or component patch updates) where the paused
	// node, approval settings, and parallel branch structure remain compatible.
	// Mid-node pauses (approval or interrupt waits, cp.Key != "") may be upgraded
	// while preserving cp.Key so pending approval keys and child operation
	// journals remain valid.
	MigrationCompatible MigrationKind = "compatible"
	// MigrationBreaking marks topology or state-schema upgrades (such as renamed
	// nodes or transformed state payloads). Only checkpoints at a clean node
	// boundary (cp.Key == "") may be migrated; mid-node pauses are refused.
	MigrationBreaking MigrationKind = "breaking"
)

// MigrationRule declares how checkpoints saved under FromVersion (and
// optionally FromPlan) may be upgraded to the compiled DurableGraph.
type MigrationRule[T any] struct {
	// FromVersion is the exact prior checkpoint Version this rule matches.
	FromVersion string
	// FromPlan optionally narrows matching to one exact prior plan digest.
	// An exact (FromVersion, FromPlan) rule takes precedence over (FromVersion, "").
	FromPlan string
	// Kind must be MigrationCompatible or MigrationBreaking.
	Kind MigrationKind
	// NodeMap optionally renames old node names to new node names in the
	// compiled graph. Only allowed when Kind == MigrationBreaking.
	NodeMap map[string]string
	// TransformState optionally upgrades the persisted business state JSON into T.
	// When nil, the old state JSON is decoded directly into T.
	TransformState func(ctx context.Context, raw json.RawMessage) (T, error)
}

// MigrationPolicy configures declarative checkpoint upgrades for a DurableGraph.
type MigrationPolicy[T any] struct {
	Rules []MigrationRule[T]
}

// WithMigrationPolicy registers declarative checkpoint migration rules on the
// DurableGraph. Rules are validated by CompileDurable.
func WithMigrationPolicy[T any](policy MigrationPolicy[T]) DurableOption[T] {
	return func(d *DurableGraph[T]) {
		copied := make([]MigrationRule[T], len(policy.Rules))
		for i, r := range policy.Rules {
			r.NodeMap = maps.Clone(r.NodeMap)
			copied[i] = r
		}
		d.migration = MigrationPolicy[T]{Rules: copied}
	}
}

func (d *DurableGraph[T]) validateMigrationPolicy() error {
	type ruleKey struct{ version, plan string }
	seen := make(map[ruleKey]bool, len(d.migration.Rules))
	for _, r := range d.migration.Rules {
		if r.FromVersion == "" || strings.TrimSpace(r.FromVersion) != r.FromVersion {
			return agentErrors.Newf(agentErrors.CodeInvalidConfig, "迁移规则需要非空且无首尾空白的 FromVersion").WithComponent("workflow").WithOperation("compile_durable")
		}
		if strings.TrimSpace(r.FromPlan) != r.FromPlan {
			return agentErrors.Newf(agentErrors.CodeInvalidConfig, "迁移规则的 FromPlan 不能含首尾空白").WithComponent("workflow").WithOperation("compile_durable")
		}
		if r.Kind != MigrationCompatible && r.Kind != MigrationBreaking {
			return agentErrors.Newf(agentErrors.CodeInvalidConfig, "迁移规则需要有效的 Kind（compatible 或 breaking）").WithComponent("workflow").WithOperation("compile_durable")
		}
		key := ruleKey{version: r.FromVersion, plan: r.FromPlan}
		if seen[key] {
			return agentErrors.Newf(agentErrors.CodeInvalidConfig, "迁移规则重复（FromVersion=%q, FromPlan=%q）", r.FromVersion, r.FromPlan).WithComponent("workflow").WithOperation("compile_durable")
		}
		seen[key] = true
		if r.Kind == MigrationCompatible && len(r.NodeMap) > 0 {
			return agentErrors.Newf(agentErrors.CodeInvalidConfig, "兼容微调迁移不允许配置 NodeMap").WithComponent("workflow").WithOperation("compile_durable")
		}
		for from, to := range r.NodeMap {
			if from == "" || to == "" {
				return agentErrors.Newf(agentErrors.CodeInvalidConfig, "NodeMap 中的节点名不能为空").WithComponent("workflow").WithOperation("compile_durable")
			}
			if to != constants.WorkflowEnd && d.graph.nodes[to] == nil {
				return agentErrors.Newf(agentErrors.CodeInvalidConfig, "NodeMap 目标节点 %q 不在当前图中", to).WithComponent("workflow").WithOperation("compile_durable")
			}
		}
	}
	return nil
}

func (d *DurableGraph[T]) matchMigrationRule(cp *durable.Snapshot) *MigrationRule[T] {
	if cp == nil || len(d.migration.Rules) == 0 {
		return nil
	}
	var wildcard *MigrationRule[T]
	for i := range d.migration.Rules {
		r := &d.migration.Rules[i]
		if r.FromVersion != cp.Version {
			continue
		}
		if r.FromPlan != "" {
			if r.FromPlan == cp.Plan {
				return r
			}
			continue
		}
		wildcard = r
	}
	return wildcard
}

// checkMigrationMetadata validates whether cp can be migrated by rule without
// running TransformState or writing to storage. It returns the decoded metadata
// and the target node name (after NodeMap, if any).
func (d *DurableGraph[T]) checkMigrationMetadata(id string, cp *durable.Snapshot, rule *MigrationRule[T]) (graphState[json.RawMessage], string, error) {
	var meta graphState[json.RawMessage]
	if cp == nil || rule == nil || cp.RunID != id || cp.Next < 0 || cp.Next > d.graph.config.MaxSteps || json.Unmarshal(cp.Data, &meta) != nil {
		return meta, "", agentErrors.Newf(agentErrors.CodeStateValidation, "checkpoint does not match versioned graph or is corrupt").WithComponent("workflow").WithOperation("migrate_checkpoint")
	}
	if cp.Key == "" && meta.KeyPlan != "" {
		return meta, "", agentErrors.Newf(agentErrors.CodeStateValidation, "corrupt graph execution key plan").WithComponent("workflow").WithOperation("migrate_checkpoint")
	}
	oldKeyPlan := cp.Plan
	if meta.KeyPlan != "" {
		oldKeyPlan = meta.KeyPlan
	}
	if cp.Key != "" {
		expectedOld := graphDigest([]any{id, oldKeyPlan, meta.Node, cp.Next})
		if cp.Key != expectedOld {
			return meta, "", agentErrors.Newf(agentErrors.CodeStateValidation, "corrupt graph execution key").WithComponent("workflow").WithOperation("migrate_checkpoint")
		}
	}
	targetNode := meta.Node
	if rule.Kind == MigrationBreaking {
		if cp.Key != "" || cp.Waiting || cp.Approved || len(meta.Interrupts) > 0 || meta.Parallel != nil {
			return meta, "", agentErrors.Newf(agentErrors.CodeStateValidation, "破坏性迁移只能在节点边界执行，不能迁移节点内挂起的检查点").WithComponent("workflow").WithOperation("migrate_checkpoint")
		}
		if mapped, ok := rule.NodeMap[meta.Node]; ok {
			targetNode = mapped
		}
	}
	if targetNode != constants.WorkflowEnd && d.graph.nodes[targetNode] == nil {
		return meta, "", agentErrors.Newf(agentErrors.CodeStateValidation, "迁移后的节点 %q 不在当前图中", targetNode).WithComponent("workflow").WithOperation("migrate_checkpoint")
	}
	candidate := meta
	candidate.Node = targetNode
	if cp.Key != "" {
		candidate.KeyPlan = oldKeyPlan
	} else {
		candidate.KeyPlan = ""
	}
	if err := d.validateContinuationMetadata(id, cp, candidate); err != nil {
		return meta, "", err
	}
	return meta, targetNode, nil
}

func (d *DurableGraph[T]) canMigrateMetadata(id string, cp *durable.Snapshot) bool {
	rule := d.matchMigrationRule(cp)
	if rule == nil {
		return false
	}
	_, _, err := d.checkMigrationMetadata(id, cp, rule)
	return err == nil
}

func (d *DurableGraph[T]) buildMigratedCheckpoint(ctx context.Context, id string, cp *durable.Snapshot) (*durable.Snapshot, error) {
	rule := d.matchMigrationRule(cp)
	if rule == nil {
		return nil, nil
	}
	meta, targetNode, err := d.checkMigrationMetadata(id, cp, rule)
	if err != nil {
		return nil, err
	}
	var upgradedVal T
	if rule.TransformState != nil {
		upgradedVal, err = invokeTransformState(ctx, rule.TransformState, slices.Clone(meta.State))
		if err != nil {
			return nil, err
		}
	} else if err := json.Unmarshal(meta.State, &upgradedVal); err != nil {
		return nil, agentErrors.Wrap(err, agentErrors.CodeStateValidation, "迁移检查点时业务状态解码失败").WithComponent("workflow").WithOperation("migrate_checkpoint")
	}
	nextParallel := meta.Parallel
	if meta.Parallel != nil && rule.TransformState != nil {
		cloned := meta.Parallel.clone()
		if meta.Parallel.Inputs != nil {
			cloned.Inputs = make(map[string]json.RawMessage, len(meta.Parallel.Inputs))
			for branch, raw := range meta.Parallel.Inputs {
				val, terr := invokeTransformState(ctx, rule.TransformState, slices.Clone(raw))
				if terr != nil {
					return nil, terr
				}
				encoded, merr := json.Marshal(val)
				if merr != nil {
					return nil, merr
				}
				cloned.Inputs[branch] = encoded
			}
		}
		if meta.Parallel.Outputs != nil {
			cloned.Outputs = make(map[string]json.RawMessage, len(meta.Parallel.Outputs))
			for branch, raw := range meta.Parallel.Outputs {
				val, terr := invokeTransformState(ctx, rule.TransformState, slices.Clone(raw))
				if terr != nil {
					return nil, terr
				}
				encoded, merr := json.Marshal(val)
				if merr != nil {
					return nil, merr
				}
				cloned.Outputs[branch] = encoded
			}
		}
		nextParallel = cloned
	}
	nextState := graphState[T]{
		Parallel:   nextParallel,
		Node:       targetNode,
		Routing:    meta.Routing,
		State:      upgradedVal,
		Interrupts: slices.Clone(meta.Interrupts),
	}
	if cp.Key != "" {
		if meta.KeyPlan != "" {
			nextState.KeyPlan = meta.KeyPlan
		} else {
			nextState.KeyPlan = cp.Plan
		}
	}
	data, err := json.Marshal(nextState)
	if err != nil {
		return nil, err
	}
	upgraded := *cp
	upgraded.Version = d.version
	upgraded.Plan = d.plan
	upgraded.Data = data
	if _, err := d.decodeCheckpoint(id, &upgraded); err != nil {
		return nil, err
	}
	return &upgraded, nil
}

func (d *DurableGraph[T]) migrateCheckpoint(ctx context.Context, store durable.Store, id string, cp *durable.Snapshot) (*durable.Snapshot, error) {
	upgraded, err := d.buildMigratedCheckpoint(ctx, id, cp)
	if err != nil || upgraded == nil {
		return nil, err
	}
	if err := store.Save(ctx, id, upgraded); err != nil {
		return nil, err
	}
	return upgraded, nil
}

func invokeTransformState[T any](ctx context.Context, fn func(context.Context, json.RawMessage) (T, error), raw json.RawMessage) (out T, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = agentErrors.NewPanicError("workflow checkpoint state migration", r)
		}
	}()
	return fn(ctx, raw)
}
