package util

import (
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

// MariaDB : 10.6.18-MariaDB-0ubuntu0.22.04.1-log
// MySQL   : 8.0.32

func ParseVersion(versionString string) MySQLVersion {
	var version MySQLVersion
	if strings.Contains(strings.ToLower(versionString), strings.ToLower("MariaDB")) {
		vi := strings.Index(versionString, "-")
		if vi == -1 {
			return version
		}
		version.MySQLDBType = 2
		versionString = versionString[:vi]
	}
	list := strings.Split(versionString, ".")
	if len(list) == 3 {
		version.Major, _ = strconv.Atoi(list[0])
		version.Minor, _ = strconv.Atoi(list[1])
		version.Patch, _ = strconv.Atoi(list[2])
		if version.MySQLDBType == 0 {
			version.MySQLDBType = 1
		}
	}
	return version
}

type VersionSemantic int

const (
	VersionMajor VersionSemantic = 0
	VersionMinor VersionSemantic = 1
	VersionPatch VersionSemantic = 2
)
