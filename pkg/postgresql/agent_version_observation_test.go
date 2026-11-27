package postgresql

import (
	"context"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"testing"
)

func TestObservedVersionIsCopiedAndReused(t *testing.T) {
	for _, tc := range []struct {
		raw string
		num int
	}{
		{"16.3", 160003}, {"17.2", 170002},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			agent, err := newAnalysisAgentForVersion(defaultAgentOptions(), tc.raw, tc.num)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(agent.Close)
			agent.connected = panicConnectedServices{}
			want := analysis.ServerVersion{Raw: tc.raw, Num: tc.num, Major: tc.num / 10000, Minor: tc.num % 10000}
			for request := 0; request < 2; request++ {
				version := agent.ServerVersion()
				if version != want {
					t.Fatalf("request %d observed version=%+v want=%+v", request, version, want)
				}
				version.Raw, version.Num, version.Major, version.Minor = "caller mutation", 0, 0, 0
				profile := agent.VersionProfile()
				profile.Major = 0
				report, err := agent.AnalyzeStatic(context.Background(), "SELECT id FROM orders ORDER BY id ASC, name DESC")
				if err != nil {
					t.Fatal(err)
				}
				if report.Context.EngineVersion != tc.raw || report.Context.Profile.Major != want.Major || agent.ServerVersion() != want {
					t.Fatalf("request %d changed observed version/profile: %+v", request, report.Context)
				}
				if report.Assessment.NativePlan != nil || len(report.Assessment.Evaluations) != 0 || agent.store != nil {
					t.Fatal("static version reuse acquired connected evidence or a connection")
				}
			}
		})
	}
}
