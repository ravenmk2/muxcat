package sqlutil

import "strings"

// OpenObserveSelectList splits an outer SELECT into projection token lists.
// This is a display hint only. Unknown statements keep their response schema.
func OpenObserveSelectList(sql string) [][]string {
	s := cteScanner{sql, openObserve}
	first := s.next()
	if first == "WITH" {
		for first != "" && first != "SELECT" {
			first = s.topLevel()
		}
	}
	if first != "SELECT" {
		return nil
	}
	var columns [][]string
	var expr []string
	depth := 0
	for token := s.token(); ; token = s.token() {
		if depth == 0 {
			switch strings.ToUpper(token) {
			case "DISTINCT", "ALL":
				if len(columns) == 0 && len(expr) == 0 {
					continue
				}
			case "FROM", "WHERE", "GROUP", "ORDER", "LIMIT", "UNION", ";", "":
				return append(columns, expr)
			case ",":
				columns = append(columns, expr)
				expr = nil
				continue
			}
		}
		switch token {
		case "(", "[":
			depth++
		case ")", "]":
			depth--
		}
		if token == "" || depth < 0 {
			return nil
		}
		expr = append(expr, token)
	}
}
