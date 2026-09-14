package postgresql

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
)

var _ analysis.Agent = (*AnalysisAgent)(nil)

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
	if err != nil || staticResult == nil || staticResult.Status != analysis.AnalysisStatusComplete {
		t.Fatalf("offline static analysis result=%#v error=%v", staticResult, err)
	}
	_, err = agent.Explain(context.Background(), "SELECT 1")
	var analysisErr *analysis.AnalysisError
	if !errors.As(err, &analysisErr) || analysisErr.Code != analysis.ErrExplain {
		t.Fatalf("offline Explain error=%v", err)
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
	WithHypoPG(HypoPGPreferred)(&enabledOptions)
	WithSamples(true)(&enabledOptions)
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
	if statusFor(disabled.Capabilities(), analysis.CapabilitySamples) != analysis.CapabilityUnavailable {
		t.Fatal("samples must be disabled by default")
	}
	if statusFor(enabled.Capabilities(), analysis.CapabilitySamples) != analysis.CapabilityDegraded {
		t.Fatal("explicit samples should be degraded while only the no-sampling collector is implemented")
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
				if len(result.Issues) != 1 || result.Issues[0].Rule != "PG.SELECT_STAR" {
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
