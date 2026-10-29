package util

import (
	"regexp"
	"strconv"
	"strings"
)

type MySQLVersion struct {
	MySQLDBType int // 1 is MySQL, 2 is MariaDB
	Major       int
	Minor       int
	Patch       int
}

func (mv *MySQLVersion) IsValid() bool {
	if mv == nil || mv.MySQLDBType == 0 || mv.Major == 0 {
		return false
	}
	return true
}

// GEV8 : version >= MySQL8
func (mv *MySQLVersion) GEV8() bool {
	if mv.MySQLDBType == 1 {
		return mv.Major >= 8
	} else if mv.MySQLDBType == 2 {
		return mv.Major >= 10 && mv.Minor >= 6
	}
	return false
}

func (mv *MySQLVersion) IsMySQL() bool {
	return mv.MySQLDBType == 1
}

func (mv *MySQLVersion) IsMariaDB() bool {
	return mv.MySQLDBType == 2
}

// BeforeMySQL57 reports whether mv is a known MySQL release older than 5.7.
// MariaDB and unknown or invalid versions return false so callers keep the
// MySQL 5.7/8.0 behavior.
func (mv *MySQLVersion) BeforeMySQL57() bool {
	if mv == nil || !mv.IsValid() || !mv.IsMySQL() {
		return false
	}
	return mv.Major < 5 || (mv.Major == 5 && mv.Minor < 7)
}

// MariaDB : 10.6.18-MariaDB-0ubuntu0.22.04.1-log
// MySQL   : 8.0.32 or 8.0.45-0ubuntu0.24.04.1

var leadingSemanticVersionPattern = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)`)

func ParseVersion(versionString string) MySQLVersion {
	var version MySQLVersion
	versionString = strings.TrimSpace(versionString)
	if strings.Contains(strings.ToLower(versionString), "mariadb") {
		version.MySQLDBType = 2
	}
	matches := leadingSemanticVersionPattern.FindStringSubmatch(versionString)
	if len(matches) != 4 {
		return version
	}
	version.Major, _ = strconv.Atoi(matches[1])
	version.Minor, _ = strconv.Atoi(matches[2])
	version.Patch, _ = strconv.Atoi(matches[3])
	if version.MySQLDBType == 0 {
		version.MySQLDBType = 1
	}
	return version
}

type VersionSemantic int

const (
	VersionMajor VersionSemantic = 0
	VersionMinor VersionSemantic = 1
	VersionPatch VersionSemantic = 2
)
