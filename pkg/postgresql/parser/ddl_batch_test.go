package parser

import (
	"strings"
	"testing"
)

func TestParseDDLBatchTransactionAndConcurrentIndex(t *testing.T) {
	sql := "BEGIN;\nCREATE INDEX CONCURRENTLY idx ON accounts (id);\nCOMMIT;"
	batch, err := ParseDDLBatch(sql)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Statements) != 3 {
		t.Fatalf("statements=%#v", batch.Statements)
	}
	if batch.Statements[0].Kind != DDLBegin || batch.Statements[1].Kind != DDLCreateIndex || !batch.Statements[1].Concurrent || batch.Statements[2].Kind != DDLCommit {
		t.Fatalf("batch=%#v", batch.Statements)
	}
}

func TestParseDDLBatchOpenTransactionAndEnumUse(t *testing.T) {
	sql := "BEGIN;\nALTER TYPE mood ADD VALUE 'sad';\nSELECT 'sad'::mood;\n"
	batch, err := ParseDDLBatch(sql)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Statements) != 3 {
		t.Fatalf("statements=%d", len(batch.Statements))
	}
	if batch.Statements[1].Kind != DDLAlterEnum || batch.Statements[1].EnumValue != "sad" {
		t.Fatalf("enum=%#v", batch.Statements[1])
	}
	if batch.Statements[2].Kind != DDLOther {
		t.Fatalf("use=%#v", batch.Statements[2])
	}
}

func TestParseDDLBatchPolicyAndEnableRLS(t *testing.T) {
	sql := `ALTER TABLE accounts ENABLE ROW LEVEL SECURITY; CREATE POLICY p ON accounts USING (true);`
	batch, err := ParseDDLBatch(sql)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Statements) != 2 {
		t.Fatalf("statements=%#v", batch.Statements)
	}
	if batch.Statements[0].Kind != DDLAlterTable || len(batch.Statements[0].Commands) != 1 || batch.Statements[0].Commands[0].Kind != DDLEnableRowSecurity {
		t.Fatalf("enable rls=%#v", batch.Statements[0])
	}
	if batch.Statements[1].Kind != DDLCreatePolicy || batch.Statements[1].Relations[0].Name.Value != "accounts" {
		t.Fatalf("policy=%#v", batch.Statements[1])
	}
}

func TestParseDDLEnableRowSecuritySingleStatement(t *testing.T) {
	statement, err := ParseDDL(`ALTER TABLE public.accounts ENABLE ROW LEVEL SECURITY`)
	if err != nil {
		t.Fatal(err)
	}
	if statement.Kind != DDLAlterTable || len(statement.Commands) != 1 || statement.Commands[0].Kind != DDLEnableRowSecurity {
		t.Fatalf("statement=%#v", statement)
	}
}

func TestParseDDLDropIndexConcurrently(t *testing.T) {
	statement, err := ParseDDL(`DROP INDEX CONCURRENTLY accounts_email_idx`)
	if err != nil {
		t.Fatal(err)
	}
	if statement.Kind != DDLDropIndex || !statement.Concurrent {
		t.Fatalf("drop index=%#v", statement)
	}
}

func TestParseDDLBatchRejectsParameters(t *testing.T) {
	_, err := ParseDDLBatch(`BEGIN; SELECT $1;`)
	if err == nil || !strings.Contains(err.Error(), "parameter") {
		t.Fatalf("err=%v", err)
	}
}
