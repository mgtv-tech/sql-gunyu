package optimizer

// 每个 Rule 端到端负责：诊断问题 + 生成建议
type Rule interface {
	// Name 返回规则名称（用于日志和调试）
	Name() string

	// SubRules 声明子规则名（用于发现和文档生成）
	// 返回子名列表，不含父级前缀
	SubRules() []string

	// Requires 声明此规则的依赖
	// RequiresAST: 仅需 AST（可在 AnalyzeStatic 中运行）
	// RequiresExplain: 需要 Analyze 准备的 EXPLAIN 上下文
	// RequiresBoth: 需要 AST + EXPLAIN
	Requires() AnalyzerRequires

	// Analyze 执行诊断并生成建议
	Analyze(ctx *AnalyzeContext) *RuleResult
}

// PostProcessor 全局后处理器
// 在所有 Rule 执行完成后运行，处理跨 Rule 的优化逻辑
type PostProcessor interface {
	// Name 返回后处理器名称
	Name() string

	// Process 基于所有 Rule 的结果进行全局优化。
	// 返回替换后的完整 Issue 集合。没有协调动作时必须返回原集合。
	Process(ctx *AnalyzeContext, results []*RuleResult) []*Issue
}

// Registry 规则和后处理器的注册表
type Registry struct {
	rules          []Rule
	postProcessors []PostProcessor
	disabled       map[string]bool
}

// NewRegistry 创建空注册表
func NewRegistry() *Registry {
	return &Registry{
		disabled: make(map[string]bool),
	}
}

// RegisterRule 注册规则
func (r *Registry) RegisterRule(rule Rule) {
	r.rules = append(r.rules, rule)
}

// RegisterPostProcessor 注册后处理器
func (r *Registry) RegisterPostProcessor(pp PostProcessor) {
	r.postProcessors = append(r.postProcessors, pp)
}

// Rules 返回所有未禁用的规则
func (r *Registry) Rules() []Rule {
	var result []Rule
	for _, rule := range r.rules {
		if !r.disabled[rule.Name()] {
			result = append(result, rule)
		}
	}
	return result
}

// PostProcessors 返回所有未禁用的后处理器
func (r *Registry) PostProcessors() []PostProcessor {
	var result []PostProcessor
	for _, pp := range r.postProcessors {
		if !r.disabled[pp.Name()] {
			result = append(result, pp)
		}
	}
	return result
}

// DisableRule 按名称禁用规则或后处理器
func (r *Registry) DisableRule(name string) {
	r.disabled[name] = true
}

// EnableRule 按名称启用规则或后处理器
func (r *Registry) EnableRule(name string) {
	delete(r.disabled, name)
}

// AllRuleNames 返回所有规则和子规则的完整名称
func (r *Registry) AllRuleNames() []string {
	var names []string
	for _, rule := range r.rules {
		names = append(names, rule.Name())
		for _, sub := range rule.SubRules() {
			names = append(names, rule.Name()+"."+sub)
		}
	}
	return names
}

// DefaultRegistry 返回包含全部已实现规则和后处理器的注册表。
// 规则选用（静态 / 动态 / 全部）由 RuleSet / RuleFilter 在分析时完成，不在此裁剪。
func DefaultRegistry() *Registry {
	return DefaultRegistryWithConfig(nil)
}

// DefaultRegistryWithConfig 返回包含全部已实现规则和后处理器的注册表，并注入 RuleConfig。
// 调用方若只要静态或动态子集，应使用 BuiltinRuleSet / RuleFilter，而不是构建不完整的 Registry。
func DefaultRegistryWithConfig(rc *RuleConfig) *Registry {
	r := NewRegistry()
	for _, rule := range builtinMySQLRules(rc) {
		r.RegisterRule(rule)
	}
	r.RegisterPostProcessor(&diagnosticCoordinator{})
	return r
}

func builtinMySQLRules(rc *RuleConfig) []Rule {
	base := BaseRule{ruleConfig: rc}
	return []Rule{
		// AST-only rules. AnalyzeStatic runs these; BuiltinRuleSet("static") selects them.
		&SQLStyleRule{base},
		&DMLRule{base},
		&GroupByOrderByRule{base},
		&JoinStaticRule{base},
		&WhereAuditRule{base},
		&CTERule{base},

		// EXPLAIN-backed rules. BuiltinRuleSet("dynamic") selects them.
		&TableIndexRule{base},
		&JoinRule{base},
		&SortGroupRule{base},
		&SubqueryRule{base},
	}
}
