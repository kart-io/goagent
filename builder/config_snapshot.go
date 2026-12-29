package builder

import "slices"

// snapshotAgentConfig 隔离构建配置的可变容器，宿主资源与函数仍按引用共享。
func snapshotAgentConfig(config *agentConfig) *agentConfig {
	copy := *config
	copy.Reasoning = config.Reasoning.Clone()
	copy.OutputValidators = slices.Clone(config.OutputValidators)
	copy.Offloads = slices.Clone(config.Offloads)
	copy.ReturnDirectTools = slices.Clone(config.ReturnDirectTools)
	copy.PreStep = sortedRules(config.PreStep)
	copy.ToolFilters = sortedRules(config.ToolFilters)
	copy.RequestHooks = sortedRules(config.RequestHooks)
	copy.RequestErrorHooks = sortedRules(config.RequestErrorHooks)
	copy.ResponseHooks = sortedRules(config.ResponseHooks)
	copy.TurnStopping = sortedRules(config.TurnStopping)
	copy.PromptSections = slices.Clone(config.PromptSections)
	copy.PromptContexts = slices.Clone(config.PromptContexts)
	copy.TrustedSources = slices.Clone(config.TrustedSources)
	if config.ModelCache != nil {
		cache := *config.ModelCache
		cache.TagKey = slices.Clone(cache.TagKey)
		copy.ModelCache = &cache
	}
	if config.TurnMigration != nil {
		migration := *config.TurnMigration
		migration.PriorIntents = slices.Clone(migration.PriorIntents)
		copy.TurnMigration = &migration
	}
	return &copy
}
