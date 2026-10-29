package util

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMySQLVersion(t *testing.T) {
	// MariaDB : 10.6.18-MariaDB-0ubuntu0.22.04.1-log
	// MySQL   : 8.0.32

	version := ParseVersion("10.6.18-MariaDB-0ubuntu0.22.04.1-log")
	assert.Equal(t, version.MySQLDBType, 2)
	assert.Equal(t, version.Major, 10)
	assert.Equal(t, version.Minor, 6)
	assert.Equal(t, version.Patch, 18)

	version = ParseVersion("8.0.32")
	assert.Equal(t, version.MySQLDBType, 1)
	assert.Equal(t, version.Major, 8)
	assert.Equal(t, version.Minor, 0)
	assert.Equal(t, version.Patch, 32)

	version = ParseVersion("8.0.45-0ubuntu0.24.04.1")
	assert.Equal(t, version.MySQLDBType, 1)
	assert.Equal(t, version.Major, 8)
	assert.Equal(t, version.Minor, 0)
	assert.Equal(t, version.Patch, 45)
	assert.True(t, version.GEV8())

	version = ParseVersion("")
	assert.Equal(t, version.MySQLDBType, 0)
	assert.Equal(t, version.Major, 0)
	assert.Equal(t, version.Minor, 0)
	assert.Equal(t, version.Patch, 0)

	version = ParseVersion("8.0")
	assert.Equal(t, version.MySQLDBType, 0)
	assert.Equal(t, version.Major, 0)
	assert.Equal(t, version.Minor, 0)
	assert.Equal(t, version.Patch, 0)
}

func TestBeforeMySQL57(t *testing.T) {
	mysql56 := ParseVersion("5.6.23")
	mysql57 := ParseVersion("5.7.44")
	mysql80 := ParseVersion("8.0.36")
	maria := ParseVersion("10.6.18-MariaDB-0ubuntu0.22.04.1-log")
	unknown := MySQLVersion{}
	assert.True(t, mysql56.BeforeMySQL57())
	assert.False(t, mysql57.BeforeMySQL57())
	assert.False(t, mysql80.BeforeMySQL57())
	assert.False(t, maria.BeforeMySQL57())
	assert.False(t, (*MySQLVersion)(nil).BeforeMySQL57())
	assert.False(t, unknown.BeforeMySQL57())
}
