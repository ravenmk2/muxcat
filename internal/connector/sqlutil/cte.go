package sqlutil

import "strings"

// Dialect selects quoting and comment rules for SQL routing.
type Dialect int

const (
	SQLite Dialect = iota
	MySQL
	Postgres
	openObserve
)

// RouteCTE returns the SQL to execute and whether it produces rows. Keep
// the query path for unknown syntax and batches. This is a routing hint,
// not a readonly check: a CTE inside a SELECT can itself modify data.
func RouteCTE(sql string, dialect Dialect) (string, bool) {
	s := cteScanner{sql, dialect}
	// Match firstKeyword, which skips leading opening parentheses.
	for token := s.next(); token != "WITH"; token = s.next() {
		if token != "(" {
			return sql, true
		}
	}
	for token := s.topLevel(); token != ""; token = s.topLevel() {
		if token != "()" {
			continue
		}
		switch s.topLevel() {
		case "AS", ",": // column list or another CTE
			continue
		case "INSERT", "UPDATE", "DELETE", "REPLACE", "MERGE":
			return s.routeWrite(sql)
		default:
			return sql, true
		}
	}
	return sql, true
}

func (s *cteScanner) routeWrite(sql string) (string, bool) {
	returning := false
	for token := s.topLevel(); token != ""; token = s.topLevel() {
		switch token {
		case "RETURNING":
			returning = true
		case ";":
			end := len(sql) - len(s.text)
			for tail := s.next(); tail != ""; tail = s.next() {
				if tail != ";" {
					return sql, true // another statement
				}
			}
			// go-sqlite3 treats a trailing comment after a semicolon
			// as an empty statement and loses the preceding result.
			if s.dialect == SQLite {
				sql = sql[:end]
			}
			return sql, returning
		}
	}
	return sql, returning
}

type cteScanner struct {
	text    string
	dialect Dialect
}

// topLevel collapses each parenthesized group into one token. In particular,
// a RETURNING inside a CTE body cannot determine the outer result.
func (s *cteScanner) topLevel() string {
	token := s.next()
	if token != "(" {
		return token
	}
	for depth := 1; depth > 0; {
		switch s.next() {
		case "(":
			depth++
		case ")":
			depth--
		case "":
			return ""
		}
	}
	return "()"
}

// next skips whitespace and comments, treating quoted text as one opaque
// token so parentheses, semicolons and keywords in it cannot affect routing.
func (s *cteScanner) next() string {
	return strings.ToUpper(s.token())
}

// token preserves identifier spelling for consumers that display column names.
func (s *cteScanner) token() string {
	for {
		q := strings.TrimLeft(s.text, " \t\r\n\f\v")
		if q == "" {
			return ""
		}
		s.text = q[1:]
		switch {
		case strings.HasPrefix(q, "--") || s.dialect == MySQL && q[0] == '#':
			_, s.text, _ = strings.Cut(q, "\n")
		case strings.HasPrefix(q, "/*"):
			s.text = q[2:]
			for depth := 1; depth > 0 && s.text != ""; {
				switch {
				case strings.HasPrefix(s.text, "*/"):
					depth--
					s.text = s.text[2:]
				case (s.dialect == Postgres || s.dialect == openObserve) && strings.HasPrefix(s.text, "/*"):
					depth++
					s.text = s.text[2:]
				default:
					s.text = s.text[1:]
				}
			}
		case s.dialect == SQLite && q[0] == '[':
			_, s.text, _ = strings.Cut(s.text, "]")
			return "?"
		case (s.dialect == Postgres || s.dialect == openObserve) && q[0] == '$':
			i := 1
			for i < len(q) && wordByte(q[i]) {
				i++
			}
			if i < len(q) && q[i] == '$' {
				_, s.text, _ = strings.Cut(q[i+1:], q[:i+1])
			}
			return "?"
		case s.dialect == Postgres && (q[0] == 'e' || q[0] == 'E') && strings.HasPrefix(s.text, "'"):
			s.text = s.text[1:]
			s.skipQuoted('\'', true)
			return "?"
		case q[0] == '\'' || q[0] == '"' || q[0] == '`' && s.dialect != Postgres:
			s.skipQuoted(q[0], s.dialect == MySQL && q[0] != '`')
			if s.dialect == openObserve && q[0] != '\'' {
				return q[:len(q)-len(s.text)]
			}
			return "?"
		case wordByte(q[0]):
			i := 1
			for i < len(q) && (wordByte(q[i]) || q[i] == '$') {
				i++
			}
			s.text = q[i:]
			return q[:i]
		default:
			return q[:1]
		}
	}
}

func wordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c >= 128
}

func (s *cteScanner) skipQuoted(quote byte, backslash bool) {
	for len(s.text) > 0 {
		c := s.text[0]
		s.text = s.text[1:]
		if backslash && c == '\\' && s.text != "" {
			s.text = s.text[1:]
		} else if c == quote {
			if s.text == "" || s.text[0] != quote {
				return
			}
			s.text = s.text[1:] // doubled delimiter
		}
	}
}
