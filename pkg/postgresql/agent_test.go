package postgresql

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
)

var _ analysis.Agent = (*AnalysisAgent)(nil)

func testAgentConfigWithDiagnosticPolicy(policy analysis.DiagnosticPolicy) AgentConfig {
	config := DefaultAgentConfig()
	config.DiagnosticPolicy = policy
	return config
}

func testAgentConfigWithForbiddenFunctions(names ...string) AgentConfig {
	config := DefaultAgentConfig()
	config.RulePolicy.ForbiddenFunctions = append([]string(nil), names...)
	return config
}

func testAgentConfigWithOptimization(mode HypoPGMode) AgentConfig {
	config := DefaultAgentConfig()
	config.OptimizationConfig.HypoPGMode = mode
	return config
}

func TestNewAnalysisAgentOfflineSkeleton(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatalf("NewAnalysisAgent offline: %v", err)
	}
	t.Cleanup(agent.Close)

	if agent.Engine() != analysis.EnginePostgreSQL {
		t.Fatalf("engine=%s", agent.Engine())
	}
	if got := agent.ServerVersion(); got != (analysis.ServerVersion{}) {
		t.Fatalf("offline version=%#v", got)
	}
	if got := agent.VersionProfile(); got != (analysis.VersionProfile{}) {
		t.Fatalf("offline profile=%#v", got)
	}

	staticResult, err := agent.AnalyzeStatic(context.Background(), "SELECT 1")
	if err != nil || staticResult == nil || staticResult.Summary.Status != analysis.AnalysisStatusComplete {
		t.Fatalf("offline static analysis result=%#v error=%v", staticResult, err)
	}
	_, err = agent.Explain(context.Background(), "SELECT 1")
	var analysisErr *analysis.AnalysisError
	if !errors.As(err, &analysisErr) || analysisErr.Code != analysis.ErrExplain {
		t.Fatalf("offline Explain error=%v", err)
	}
}

func TestNewAnalysisAgentRejectsInvalidDiagnosticPolicy(t *testing.T) {
	policies := []analysis.DiagnosticPolicy{
		{Thresholds: analysis.DiagnosticThresholds{LargeTableRows: -1}},
		{Severity: analysis.SeverityPolicy{Overrides: map[string]analysis.Severity{"SELECT_STAR": analysis.Severity(5)}}},
	}
	for _, policy := range policies {
		_, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(testAgentConfigWithDiagnosticPolicy(policy)))
		if err == nil || !strings.Contains(err.Error(), "invalid PostgreSQL diagnostic policy") {
			t.Fatalf("NewAnalysisAgent error = %v, want invalid policy error", err)
		}
	}
}

func TestAnalysisAgentResolvesPartialDiagnosticPolicy(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(testAgentConfigWithDiagnosticPolicy(analysis.DiagnosticPolicy{
		Thresholds: analysis.DiagnosticThresholds{LargeTableRows: 25_000},
	})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	got := agent.options.agentConfig.DiagnosticPolicy.Thresholds
	if got.LargeTableRows != 25_000 || got.LargeScanRows != 1_000 || got.LargeSortRows != 10_000 {
		t.Fatalf("resolved thresholds = %+v", got)
	}
}

func TestAnalysisAgentDiagnosticPolicyIsFrozenAndTypeOverrideWins(t *testing.T) {
	policy := analysis.DefaultDiagnosticPolicy()
	policy.Severity.Overrides["PG.SELECT_STAR"] = analysis.SeverityWarning
	policy.Severity.Overrides["SELECT_STAR"] = analysis.SeverityCritical

	agent, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(testAgentConfigWithDiagnosticPolicy(policy)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	policy.Severity.Overrides["SELECT_STAR"] = analysis.SeverityInfo

	result, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM users")
	if err != nil {
		t.Fatal(err)
	}
	var issue *analysis.Issue
	for _, candidate := range result.Issues {
		if candidate != nil && candidate.Type == "SELECT_STAR" {
			issue = candidate
			break
		}
	}
	if issue == nil || issue.Severity != analysis.SeverityCritical {
		t.Fatalf("SELECT_STAR issue = %#v, want frozen type override Critical", issue)
	}
}

func TestAnalysisAgentConfigIsFrozen(t *testing.T) {
	config := DefaultAgentConfig()
	config.DiagnosticPolicy.Severity.Overrides["SELECT_STAR"] = analysis.SeverityCritical
	config.RulePolicy.DisabledRules["PG.LIMIT_WITHOUT_ORDER"] = true
	config.RulePolicy.ForbiddenFunctions = []string{" Pg_Catalog.LoWeR "}
	config.RulePolicy.PriorityOverrides["SELECT_STAR"] = 8
	config.RulePolicy.OrderByWideMinimumWidth = 512
	config.OptimizationConfig.HypoPGMode = HypoPGPreferred

	agent, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(config))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	config.DiagnosticPolicy.Severity.Overrides["SELECT_STAR"] = analysis.SeverityInfo
	config.RulePolicy.DisabledRules["PG.LIMIT_WITHOUT_ORDER"] = false
	config.RulePolicy.ForbiddenFunctions[0] = "pg_sleep"
	config.RulePolicy.PriorityOverrides["SELECT_STAR"] = 1
	config.RulePolicy.OrderByWideMinimumWidth = 1
	config.OptimizationConfig.HypoPGMode = HypoPGDisabled

	frozen := agent.options.agentConfig
	if frozen.DiagnosticPolicy.Severity.Overrides["SELECT_STAR"] != analysis.SeverityCritical ||
		!frozen.RulePolicy.DisabledRules["PG.LIMIT_WITHOUT_ORDER"] ||
		len(frozen.RulePolicy.ForbiddenFunctions) != 1 || frozen.RulePolicy.ForbiddenFunctions[0] != "pg_catalog.lower" ||
		frozen.RulePolicy.PriorityOverrides["SELECT_STAR"] != 8 ||
		frozen.RulePolicy.OrderByWideMinimumWidth != 512 ||
		frozen.OptimizationConfig.HypoPGMode != HypoPGPreferred {
		t.Fatalf("frozen Agent config changed after caller mutation: %#v", frozen)
	}
}

func TestNewAnalysisAgentRejectsInvalidRuleAndOptimizationConfigBeforeConnecting(t *testing.T) {
	tests := []struct {
		name   string
		config AgentConfig
		want   string
	}{
		{name: "rule policy", config: func() AgentConfig {
			config := DefaultAgentConfig()
			config.RulePolicy.MaximumRelations = -1
			return config
		}(), want: "invalid PostgreSQL rule policy"},
		{name: "optimization config", config: func() AgentConfig {
			config := DefaultAgentConfig()
			config.OptimizationConfig.HypoPGMode = HypoPGMode("BROKEN")
			return config
		}(), want: "invalid PostgreSQL optimization configuration"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := NewAnalysisAgent(context.Background(), "postgres://127.0.0.1:1/db", WithAgentConfig(test.config))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("NewAnalysisAgent error = %v, want %q before connection", err, test.want)
			}
		})
	}
}

func TestAnalysisAgentRuleAndDiagnosticOverrides(t *testing.T) {
	config := DefaultAgentConfig()
	config.RulePolicy.PriorityOverrides["PG.SELECT_STAR"] = 3
	config.RulePolicy.PriorityOverrides["SELECT_STAR"] = 8
	config.DiagnosticPolicy.Severity.Overrides["PG.SELECT_STAR"] = analysis.SeverityInfo
	config.DiagnosticPolicy.Severity.Overrides["SELECT_STAR"] = analysis.SeverityCritical
	agent, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(config))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	result, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM users")
	if err != nil {
		t.Fatal(err)
	}
	var issue *analysis.Issue
	for _, candidate := range result.Issues {
		if candidate != nil && candidate.Type == "SELECT_STAR" {
			issue = candidate
			break
		}
	}
	if issue == nil || issue.Severity != analysis.SeverityCritical || len(issue.Suggestions) != 1 || issue.Suggestions[0].Priority != 8 {
		t.Fatalf("SELECT_STAR overrides = %#v", issue)
	}
}

func TestAnalysisAgentDisabledRulesAffectStaticAnalysis(t *testing.T) {
	config := DefaultAgentConfig()
	config.RulePolicy.DisabledRules["PG.SELECT_STAR"] = true
	agent, err := NewAnalysisAgent(context.Background(), "", WithAgentConfig(config))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	result, err := agent.AnalyzeStatic(context.Background(), "SELECT * FROM users")
	if err != nil {
		t.Fatal(err)
	}
	for _, issue := range result.Issues {
		if issue != nil && issue.Rule == "PG.SELECT_STAR" {
			t.Fatalf("disabled rule survived: %#v", issue)
		}
	}
}

func TestAgentProfileAndCapabilitiesForSupportedVersion(t *testing.T) {
	agent, err := newAnalysisAgentForVersion(agentOptions{}, "17.2", 170002)
	if err != nil {
		t.Fatal(err)
	}
	if got := agent.VersionProfile(); got.ID != "postgresql/17/v1" || got.Major != 17 || !got.Reference {
		t.Fatalf("profile=%#v", got)
	}
	if got := agent.ServerVersion(); got.Raw != "17.2" || got.Num != 170002 || got.Major != 17 || got.Minor != 2 {
		t.Fatalf("server version=%#v", got)
	}

	first := agent.Capabilities()
	second := agent.Capabilities()
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("capabilities are unstable\n%#v\n%#v", first, second)
	}
	if len(first) == 0 {
		t.Fatal("capabilities are empty")
	}
	first[0].Reason = "mutated"
	if reflect.DeepEqual(first, agent.Capabilities()) {
		t.Fatal("Capabilities returned an aliased slice")
	}
}

func TestConnectedUnsupportedVersionFailsFast(t *testing.T) {
	for _, version := range []int{150009, 180000} {
		_, err := newAnalysisAgentForVersion(agentOptions{}, "unsupported", version)
		var analysisErr *analysis.AnalysisError
		if !errors.As(err, &analysisErr) {
			t.Fatalf("version %d error=%v", version, err)
		}
		if analysisErr.Code != analysis.ErrUnsupportedServerVersion || analysisErr.Stage != analysis.StageProfile {
			t.Fatalf("version %d structured error=%#v", version, analysisErr)
		}
	}
}

func TestStatisticsPermissionErrorMapsToPublicError(t *testing.T) {
	err := connectedStageError(analysis.StageMetadata, "collect PostgreSQL metadata/statistics", &pgdb.StatisticsPermissionError{
		OID: 42, Schema: "private", Relation: "orders",
	})
	var analysisErr *analysis.AnalysisError
	if !errors.As(err, &analysisErr) || analysisErr.Code != analysis.ErrInsufficientPrivileges || analysisErr.Capability != analysis.CapabilityStatistics {
		t.Fatalf("structured error=%#v", err)
	}
}

func TestOptionsAffectCapabilities(t *testing.T) {
	disabled, err := newAnalysisAgentForVersion(defaultAgentOptions(), "16.4", 160004)
	if err != nil {
		t.Fatal(err)
	}
	enabledOptions := defaultAgentOptions()
	WithAgentConfig(testAgentConfigWithOptimization(HypoPGPreferred))(&enabledOptions)
	enabled, err := newAnalysisAgentForVersion(enabledOptions, "16.4", 160004)
	if err != nil {
		t.Fatal(err)
	}

	if statusFor(disabled.Capabilities(), analysis.CapabilityHypoPG) != analysis.CapabilityUnavailable {
		t.Fatal("HypoPG must be disabled by default")
	}
	if statusFor(enabled.Capabilities(), analysis.CapabilityHypoPG) != analysis.CapabilityDegraded {
		t.Fatal("preferred HypoPG should remain degraded until the per-request runtime probe succeeds")
	}
	if statusFor(disabled.Capabilities(), analysis.CapabilitySamples) != analysis.CapabilityUnavailable ||
		statusFor(enabled.Capabilities(), analysis.CapabilitySamples) != analysis.CapabilityUnavailable {
		t.Fatal("samples must remain unavailable until an explicit sampling execution path exists")
	}
}

func TestAgentInvalidatesEveryCachedLevelForNamedRelation(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	identity := pgdb.PlanningIdentity{Profile: "postgresql/17/v1", DatabaseOID: 1, EffectiveRoleOID: 10}
	baseKey := pgdb.MetadataCacheKey{Identity: identity, Level: pgdb.MetadataBase, RelationOID: 42}
	statsKey := pgdb.MetadataCacheKey{Identity: identity, Level: pgdb.MetadataStats, RelationOID: 42}
	unrelatedKey := pgdb.MetadataCacheKey{Identity: identity, Level: pgdb.MetadataStats, RelationOID: 43}
	agent.metadataCache.Put(baseKey, &pgdb.Relation{OID: 42, Schema: "sales", Name: "orders"})
	agent.metadataCache.Put(statsKey, &pgdb.Relation{OID: 42, Schema: "sales", Name: "orders", Tuples: 100})
	agent.metadataCache.Put(unrelatedKey, &pgdb.Relation{OID: 43, Schema: "sales", Name: "accounts"})

	agent.InvalidateTableInfoCache("sales", "orders")
	if _, ok := agent.metadataCache.Get(baseKey); ok {
		t.Fatal("base metadata survived named invalidation")
	}
	if _, ok := agent.metadataCache.Get(statsKey); ok {
		t.Fatal("statistics metadata survived named invalidation")
	}
	if _, ok := agent.metadataCache.Get(unrelatedKey); !ok {
		t.Fatal("named invalidation removed an unrelated relation")
	}
}

func TestAgentCloseClearsMetadataCache(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	identity := pgdb.PlanningIdentity{Profile: "postgresql/17/v1", DatabaseOID: 1, EffectiveRoleOID: 10}
	key := pgdb.MetadataCacheKey{Identity: identity, Level: pgdb.MetadataStats, RelationOID: 42}
	agent.cacheRelations(identity, []*pgdb.Relation{{OID: 42, Schema: "sales", Name: "orders", Tuples: 100}})
	if got, ok := agent.metadataCache.Get(key); !ok || got.Tuples != 100 {
		t.Fatalf("open agent did not cache relation statistics: %#v, %v", got, ok)
	}

	agent.Close()
	if _, ok := agent.metadataCache.Get(key); ok {
		t.Fatal("metadata cache survived Close")
	}
	agent.Close()
	if _, ok := agent.metadataCache.Get(key); ok {
		t.Fatal("second Close restored metadata")
	}
}

func TestAgentCloseRejectsDelayedMetadataPublication(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	identity := pgdb.PlanningIdentity{Profile: "postgresql/17/v1", DatabaseOID: 1, EffectiveRoleOID: 10}
	relations := []*pgdb.Relation{
		{OID: 42, Schema: "sales", Name: "orders", Tuples: 100},
		{OID: 43, Schema: "sales", Name: "accounts", Tuples: 20},
	}
	ready, publish, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		// An in-flight Analyze can finish its database work before Close and
		// only publish the collected metadata after its what-if work completes.
		close(ready)
		<-publish
		agent.cacheRelations(identity, relations)
		close(done)
	}()
	<-ready
	agent.Close()
	close(publish)
	<-done

	for _, relation := range relations {
		key := pgdb.MetadataCacheKey{Identity: identity, Level: pgdb.MetadataStats, RelationOID: relation.OID}
		if _, ok := agent.metadataCache.Get(key); ok {
			t.Errorf("in-flight analysis repopulated relation %d after Close", relation.OID)
		}
	}
	agent.Close()
	for _, relation := range relations {
		key := pgdb.MetadataCacheKey{Identity: identity, Level: pgdb.MetadataStats, RelationOID: relation.OID}
		if _, ok := agent.metadataCache.Get(key); ok {
			t.Errorf("relation %d remains cached after repeated Close", relation.OID)
		}
	}
}

func TestAgentConcurrentMetadataPublicationAndClose(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	identity := pgdb.PlanningIdentity{Profile: "postgresql/17/v1", DatabaseOID: 1, EffectiveRoleOID: 10}
	start := make(chan struct{})
	var workers sync.WaitGroup
	const publishers = 8
	for worker := 0; worker < publishers; worker++ {
		workers.Add(1)
		go func(oid uint32) {
			defer workers.Done()
			<-start
			relations := []*pgdb.Relation{{OID: oid, Schema: "sales", Name: "orders", Tuples: 100}}
			for i := 0; i < 32; i++ {
				agent.cacheRelations(identity, relations)
			}
		}(uint32(worker + 1))
	}
	for i := 0; i < 2; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			agent.Close()
		}()
	}
	close(start)
	workers.Wait()
	for oid := uint32(1); oid <= publishers; oid++ {
		key := pgdb.MetadataCacheKey{Identity: identity, Level: pgdb.MetadataStats, RelationOID: oid}
		if _, ok := agent.metadataCache.Get(key); ok {
			t.Errorf("concurrent publication retained relation %d after Close", oid)
		}
	}
}

func TestOfflineAgentConcurrentStaticRequestsAreStable(t *testing.T) {
	agent, err := NewAnalysisAgent(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	const workers = 16
	const iterations = 20
	failures := make(chan error, workers)
	var wait sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for iteration := 0; iteration < iterations; iteration++ {
				result, analyzeErr := agent.AnalyzeStatic(context.Background(), "SELECT * FROM accounts")
				if analyzeErr != nil {
					failures <- analyzeErr
					return
				}
				if len(result.Issues) != 2 || migrationIssueByRule(result, "PG.SELECT_STAR") == nil || migrationIssueByRule(result, "PG.SELECT_WITHOUT_WHERE") == nil {
					failures <- errors.New("concurrent static analysis returned an unstable result")
					return
				}
			}
		}()
	}
	wait.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
}

func statusFor(capabilities []analysis.CapabilityStatus, id analysis.CapabilityID) analysis.CapabilitySupport {
	for _, capability := range capabilities {
		if capability.ID == id {
			return capability.Status
		}
	}
	return ""
}
