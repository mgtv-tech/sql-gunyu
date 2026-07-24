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
