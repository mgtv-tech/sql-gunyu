package mysql_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/optimizer"
)

func TestMySQLAuditIntegrationSuite(t *testing.T) {
	suite.Run(t, new(mysqlAuditIntegrationSuite))
}

func TestMySQLI18NIntegration(t *testing.T) {
	dsn := mustGetMySQLTestDSN(t)
	catalog := locale.NewCatalog()
	require.NoError(t, catalog.LoadTranslateFiles(
		filepath.Join("..", "..", "locales", "common", "zh.toml"),
		filepath.Join("..", "..", "locales", "mysql", "zh.toml"),
	))

	agentEN, err := mysql.NewAgent(
		context.Background(),
		dsn,
		mysql.WithDefaultLanguage("en"),
		mysql.WithLocaleCatalog(catalog),
	)
	require.NoError(t, err)
	defer agentEN.Close()

	agentZH, err := mysql.NewAgent(
		context.Background(),
		dsn,
		mysql.WithDefaultLanguage("zh"),
		mysql.WithLocaleCatalog(catalog),
	)
	require.NoError(t, err)
	defer agentZH.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("default_language_en", func(t *testing.T) {
		result, err := agentEN.Analyze(ctx, "SELECT * FROM users")
		require.NoError(t, err)
		found := false
		for _, issue := range result.Issues {
			if issue != nil && issue.Type == optimizer.IssueSelectStar {
				require.Contains(t, issue.Message, "SELECT *")
				found = true
				break
			}
		}
		require.True(t, found, "expected SELECT STAR issue with English message")
	})

	t.Run("default_language_zh", func(t *testing.T) {
		result, err := agentZH.Analyze(ctx, "SELECT * FROM users")
		require.NoError(t, err)
		found := false
		for _, issue := range result.Issues {
			if issue != nil && issue.Type == optimizer.IssueSelectStar {
				require.Contains(t, issue.Message, "避免")
				found = true
				break
			}
		}
		require.True(t, found, "expected SELECT STAR issue with Chinese message")
	})

	t.Run("request_language_override_zh", func(t *testing.T) {
		result, err := agentEN.Analyze(ctx, "SELECT * FROM users", mysql.WithRequestLanguage("zh"))
		require.NoError(t, err)
		found := false
		for _, issue := range result.Issues {
			if issue != nil && issue.Type == optimizer.IssueSelectStar {
				require.Contains(t, issue.Message, "避免")
				found = true
				break
			}
		}
		require.True(t, found, "expected SELECT STAR issue with Chinese message when overridden")
	})

	t.Run("request_language_override_en", func(t *testing.T) {
		result, err := agentZH.Analyze(ctx, "SELECT * FROM users", mysql.WithRequestLanguage("en"))
		require.NoError(t, err)
		found := false
		for _, issue := range result.Issues {
			if issue != nil && issue.Type == optimizer.IssueSelectStar {
				require.Contains(t, issue.Message, "SELECT *")
				found = true
				break
			}
		}
		require.True(t, found, "expected SELECT STAR issue with English message when overridden")
	})
}

type mysqlAuditIntegrationSuite struct {
	suite.Suite
	env *mysqlAuditIntegrationEnv
}

func (s *mysqlAuditIntegrationSuite) SetupSuite() {
	s.env = mustNewMySQLAuditIntegrationEnv(s.T())
}

func (s *mysqlAuditIntegrationSuite) TearDownSuite() {
	if s.env != nil {
		s.env.Close()
	}
}

func (s *mysqlAuditIntegrationSuite) TestIndexWhere() {
	runMySQLAuditIndexWhereCases(s.T(), s.env)
}

func (s *mysqlAuditIntegrationSuite) TestSortGroup() {
	runMySQLAuditSortGroupCases(s.T(), s.env)
}

func (s *mysqlAuditIntegrationSuite) TestJoin() {
	runMySQLAuditJoinCases(s.T(), s.env)
}

func (s *mysqlAuditIntegrationSuite) TestSubquery() {
	runMySQLAuditSubqueryCases(s.T(), s.env)
}

func (s *mysqlAuditIntegrationSuite) TestSQLStyle() {
	runMySQLAuditSQLStyleCases(s.T(), s.env)
}
