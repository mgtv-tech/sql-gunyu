//go:build mysql_integration

package mysql_test

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
)

func TestMySQLAuditIntegrationSuite(t *testing.T) {
	suite.Run(t, new(mysqlAuditIntegrationSuite))
}

func TestMySQLConnectedAuditSmoke(t *testing.T) {
	env := mustNewMySQLAuditIntegrationEnv(t)
	t.Cleanup(env.Close)

	runMySQLAuditCase(t, env, auditCase{
		Name: "connected full scan and index recommendation",
		SQL:  "SELECT id, name FROM users WHERE city = 'city_0001'",
		ExpectIssue: []*optimizer.Issue{{
			Type: optimizer.IssueFullTableScan,
			Suggestions: []*optimizer.Suggestion{{
				Actions: []*optimizer.SugAction{{
					Type: optimizer.SugCreateIndex,
					SQL:  expectedCreateIndexSQL(env.schema, "idx_users_city_name", "users", "city", "name"),
				}},
			}},
		}},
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

func (s *mysqlAuditIntegrationSuite) TestJoin() {
	runMySQLAuditJoinCases(s.T(), s.env)
}

func (s *mysqlAuditIntegrationSuite) TestSubquery() {
	runMySQLAuditSubqueryCases(s.T(), s.env)
}
