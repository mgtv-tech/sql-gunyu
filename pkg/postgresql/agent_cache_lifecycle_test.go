package postgresql

import (
	"context"
	"testing"
	"time"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
)

func TestCloseReleasesMetadataCache(t *testing.T) {
	config := pgdb.DefaultMetadataCacheConfig()
	config.SweepInterval = time.Hour
	agent, err := NewAnalysisAgent(context.Background(), "", WithMetadataCacheConfig(config))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	config.MaxBaseEntries = 0
	online, closed := migrationOnlineResources(t)
	agent.openResources = func(context.Context, string) (*onlineResources, error) { return online, nil }
	if err := agent.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	key := pgdb.MetadataCacheKey{RelationOID: 7, Level: pgdb.MetadataStats}
	agent.metadataCache.Put(key, &pgdb.Relation{OID: 7, Schema: "public", Name: "users", Tuples: 100})
	if relation, ok := agent.metadataCache.Get(key); !ok || relation.Tuples != 100 {
		t.Fatal("frozen metadata policy did not retain seeded evidence")
	}
	agent.Close()
	if _, ok := agent.metadataCache.Get(key); ok {
		t.Fatal("metadata survived close")
	}
	agent.Close()
	if closed.Load() != 1 {
		t.Fatalf("pool closed %d times", closed.Load())
	}
}
