package utils

import "strings"

func cleanMetadata(value string) string {
	value = strings.TrimSpace(value)

	if strings.HasPrefix(value, "['") &&
		strings.HasSuffix(value, "']") {
		value = strings.TrimPrefix(value, "['")
		value = strings.TrimSuffix(value, "']")
	}

	if value == "['']" || value == "[]" {
		return ""
	}

	value = strings.ReplaceAll(value, "', '", ", ")
	value = strings.Trim(value, "[]'\" ")

	return strings.TrimSpace(value)
}
