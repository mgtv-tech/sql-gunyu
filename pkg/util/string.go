package util

import (
	"unsafe"
)

// BytesToString converts byte slice to string without a memory allocation.
func BytesToString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	// 直接将 []byte 的底层指针转换为 string
	return unsafe.String(unsafe.SliceData(b), len(b))
}

// StringToBytes converts string to byte slice without a memory allocation.
func StringToBytes(s string) []byte {
	if s == "" {
		return nil
	}
	// 直接将 string 的底层指针转换为 []byte
	return unsafe.Slice(unsafe.StringData(s), len(s))
}
