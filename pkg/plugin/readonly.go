package plugin

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// validateReadOnlySQL rejects non-read-only SQL statements (DML, DDL, PL/SQL,
// transaction/session control, and multi-statement batches) before they reach
// Oracle. Comments (-- and /* ... */), quoted literals/identifiers, and Oracle
// alternative q-quoted strings are skipped safely.
func validateReadOnlySQL(sql string) error {
	trimmed := strings.TrimSpace(sql)
	if trimmed == "" {
		return nil
	}

	firstToken := ""
	prevToken := ""
	inWord := false
	wordStart := 0

	finishWord := func(end int) error {
		if !inWord {
			return nil
		}
		tok := strings.ToUpper(trimmed[wordStart:end])
		inWord = false
		if firstToken == "" {
			firstToken = tok
		}
		if prevToken == "FOR" && tok == "UPDATE" {
			return fmt.Errorf("read-only mode rejects FOR UPDATE locking clauses")
		}
		prevToken = tok
		return nil
	}

	for i := 0; i < len(trimmed); {
		c := trimmed[i]

		// Oracle alternative q-quoted string: q'[...]'
		if !inWord && i+1 < len(trimmed) && (c == 'q' || c == 'Q') && trimmed[i+1] == '\'' {
			if i+2 >= len(trimmed) {
				return fmt.Errorf("unterminated Oracle quoted string")
			}
			delim, width := utf8.DecodeRuneInString(trimmed[i+2:])
			if delim == utf8.RuneError && width == 1 {
				return fmt.Errorf("invalid UTF-8 in Oracle quoted string delimiter")
			}
			end := delim
			switch delim {
			case '[':
				end = ']'
			case '{':
				end = '}'
			case '(':
				end = ')'
			case '<':
				end = '>'
			}
			closer := string(end) + "'"
			bodyStart := i + 2 + width
			j := strings.Index(trimmed[bodyStart:], closer)
			if j < 0 {
				return fmt.Errorf("unterminated Oracle quoted string")
			}
			i = bodyStart + j + len(closer)
			prevToken = ""
			continue
		}

		// Standard single- or double-quoted literal/identifier.
		if c == '\'' || c == '"' {
			if err := finishWord(i); err != nil {
				return err
			}
			q := c
			i++
			closed := false
			for i < len(trimmed) {
				if trimmed[i] == q {
					i++
					if i < len(trimmed) && trimmed[i] == q {
						i++
						continue
					}
					closed = true
					break
				}
				i++
			}
			if !closed {
				return fmt.Errorf("unterminated SQL quote")
			}
			prevToken = ""
			continue
		}

		// Line comment.
		if strings.HasPrefix(trimmed[i:], "--") {
			if err := finishWord(i); err != nil {
				return err
			}
			j := strings.IndexByte(trimmed[i:], '\n')
			if j < 0 {
				break
			}
			i += j + 1
			continue
		}

		// Block comment (including Oracle optimizer hints /*+ ... */).
		if strings.HasPrefix(trimmed[i:], "/*") {
			if err := finishWord(i); err != nil {
				return err
			}
			j := strings.Index(trimmed[i+2:], "*/")
			if j < 0 {
				return fmt.Errorf("unterminated SQL comment")
			}
			i += j + 4
			continue
		}

		// Reject embedded semicolons (multi-statement batches).
		if c == ';' {
			if err := finishWord(i); err != nil {
				return err
			}
			if firstToken != "" && firstToken != "SELECT" && firstToken != "WITH" && firstToken != "(" {
				return fmt.Errorf("read-only mode allows only SELECT or WITH queries (got %s)", firstToken)
			}
			rest := strings.TrimSpace(trimmed[i+1:])
			if rest != "" {
				return fmt.Errorf("read-only mode rejects multiple SQL statements")
			}
			break
		}

		isIdent := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
		if isIdent {
			if !inWord {
				wordStart = i
				inWord = true
			}
		} else {
			if err := finishWord(i); err != nil {
				return err
			}
			if firstToken == "" && c == '(' {
				firstToken = "("
			}
			if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
				prevToken = ""
			}
		}
		i++
	}
	if err := finishWord(len(trimmed)); err != nil {
		return err
	}

	switch firstToken {
	case "", "SELECT", "WITH", "(":
		return nil
	default:
		return fmt.Errorf("read-only mode allows only SELECT or WITH queries (got %s)", firstToken)
	}
}
