//go:build !windows

package exec

import "strings"

// decode keeps valid UTF-8 and replaces invalid bytes.
func decode(b []byte) string {
	return strings.ToValidUTF8(string(b), "�")
}
