package output

import (
	"fmt"
	"unicode/utf8"
)

// PayloadPreview formats the 1 KiB text preview shared by message brokers.
func PayloadPreview(payload []byte) string {
	const limit = 1024
	if !utf8.Valid(payload) {
		return fmt.Sprintf("(binary, %d bytes, base64 in --json)", len(payload))
	}
	if len(payload) <= limit {
		return string(payload)
	}
	end := limit
	for !utf8.RuneStart(payload[end]) {
		end--
	}
	return fmt.Sprintf("%s... (truncated, %d bytes total)", payload[:end], len(payload))
}
