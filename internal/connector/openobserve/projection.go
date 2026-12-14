package openobserve

import (
	"regexp"
	"strings"

	"github.com/ravenmk2/muxcat/internal/connector/sqlutil"
)

var bareIdentifier = regexp.MustCompile(`^[\pL_][\pL\pN_$]*$`)

func identifier(token string) string {
	if len(token) >= 2 && (token[0] == '"' || token[0] == '`') && token[len(token)-1] == token[0] {
		quote := token[:1]
		return strings.ReplaceAll(token[1:len(token)-1], quote+quote, quote)
	}
	if bareIdentifier.MatchString(token) {
		switch strings.ToUpper(token) {
		case "NULL", "TRUE", "FALSE", "CURRENT_DATE", "CURRENT_TIME", "CURRENT_TIMESTAMP":
			return ""
		}
		return strings.ToLower(token)
	}
	return ""
}

func fieldName(expr []string) string {
	for len(expr) >= 3 && identifier(expr[0]) != "" && expr[1] == "." {
		expr = expr[2:]
	}
	if len(expr) == 1 {
		return identifier(expr[0])
	}
	return ""
}

type projectedColumn struct {
	name      string
	quoted    bool
	timestamp bool
	aggregate string // no alias: match the server's (possibly qualified) expression label
}

func projection(sql string) []projectedColumn {
	var columns []projectedColumn
	for _, expr := range sqlutil.OpenObserveSelectList(sql) {
		var col projectedColumn
		n := len(expr)
		if n == 0 {
			continue
		}
		col.quoted = strings.HasPrefix(expr[n-1], "\"") || strings.HasPrefix(expr[n-1], "`")
		if n >= 3 && strings.EqualFold(expr[n-2], "AS") {
			col.name = identifier(expr[n-1])
			expr = expr[:n-2]
		}
		field := fieldName(expr)
		col.timestamp = field == "_timestamp"
		if len(expr) >= 4 && (strings.EqualFold(expr[0], "min") || strings.EqualFold(expr[0], "max")) &&
			expr[1] == "(" && expr[len(expr)-1] == ")" && fieldName(expr[2:len(expr)-1]) == "_timestamp" {
			col.timestamp = true
			if col.name == "" {
				col.aggregate = strings.ToLower(expr[0])
				col.name = strings.Join(expr, "")
			}
		}
		if col.name == "" {
			col.name = field
		}
		if col.name != "" {
			columns = append(columns, col)
		}
	}
	return columns
}

var aggregateLabel = regexp.MustCompile(`(?i)^(min|max)\((?:[\w]+\.)*_timestamp\)$`)

// tableColumns merges recognizable projections with the actual response keys.
// A wildcard or unsupported expression contributes only keys present in hits.
func tableColumns(keys []string, cols []projectedColumn) ([]string, map[string]bool) {
	var order []string
	// Unquoted identifiers may arrive in server-preserved case. Prefer the
	// normalized spelling on collisions. Quoted identifiers match exactly.
	folded := make(map[string]string)
	for _, key := range keys {
		lower := strings.ToLower(key)
		if _, ok := folded[lower]; !ok || key == lower {
			folded[lower] = key
		}
	}
	timestamps := map[string]bool{}
	add := func(name string, timestamp bool) {
		if _, seen := timestamps[name]; !seen {
			order = append(order, name)
			timestamps[name] = timestamp
		}
	}
	for _, col := range cols {
		if col.aggregate == "" {
			if name, ok := folded[col.name]; !col.quoted && ok {
				col.name = name
			}
			add(col.name, col.timestamp)
			continue
		}
		matched := false
		for _, key := range keys {
			if m := aggregateLabel.FindStringSubmatch(key); m != nil && strings.EqualFold(m[1], col.aggregate) {
				add(key, true)
				matched = true
			}
		}
		if !matched {
			add(col.name, true)
		}
	}
	for _, key := range keys {
		add(key, key == "_timestamp")
	}
	for i, key := range order {
		if key == "_timestamp" {
			copy(order[1:i+1], order[:i])
			order[0] = key
			break
		}
	}
	return order, timestamps
}
