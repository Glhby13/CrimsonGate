package plugin

import (
	"strings"
	"testing"
)

func TestValidateReadOnlySQL(t *testing.T) {
	allowed := []string{
		"",
		"   ",
		"SELECT 1 FROM dual",
		"select 1 from dual;",
		"-- leading comment\nSELECT 1 FROM dual",
		"/* block comment */ WITH cte AS (SELECT 1 FROM dual) SELECT * FROM cte",
		"SELECT /*+ FIRST_ROWS(10) */ 'DELETE; DROP TABLE x' AS txt FROM dual",
		"SELECT q'[; DELETE FROM foo]' AS txt FROM dual",
		"(SELECT 1 FROM dual) UNION ALL (SELECT 2 FROM dual)",
		"SELECT 'FOR UPDATE' AS txt FROM dual",
		"SELECT /* FOR UPDATE */ 1 FROM dual",
	}
	for _, q := range allowed {
		if err := validateReadOnlySQL(q); err != nil {
			t.Errorf("expected allowed for %q, got error: %v", q, err)
		}
	}

	rejected := []struct {
		sql  string
		want string
	}{
		{"DELETE FROM users", "DELETE"},
		{"INSERT INTO t VALUES (1)", "INSERT"},
		{"UPDATE t SET a = 1", "UPDATE"},
		{"MERGE INTO t USING s ON (t.id=s.id)", "MERGE"},
		{"DROP TABLE users", "DROP"},
		{"ALTER SYSTEM FLUSH BUFFER_CACHE", "ALTER"},
		{"CREATE TABLE t (id NUMBER)", "CREATE"},
		{"TRUNCATE TABLE t", "TRUNCATE"},
		{"GRANT SELECT ON t TO u", "GRANT"},
		{"BEGIN NULL; END;", "BEGIN"},
		{"DECLARE x NUMBER; BEGIN NULL; END;", "DECLARE"},
		{"-- sneak\n/* comment */ DELETE FROM t", "DELETE"},
		{"SELECT 1 FROM dual; DELETE FROM t", "multiple SQL statements"},
		{"SELECT * FROM users FOR UPDATE", "FOR UPDATE"},
		{"SELECT 1 FROM dual FOR /* comment */ UPDATE NOWAIT", "FOR UPDATE"},
	}
	for _, tc := range rejected {
		err := validateReadOnlySQL(tc.sql)
		if err == nil {
			t.Errorf("expected error for %q, got nil", tc.sql)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("for %q expected error containing %q, got %v", tc.sql, tc.want, err)
		}
	}
}
