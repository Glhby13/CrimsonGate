-- Author / Agent: Codex
-- Execute as GRAFANA_RO. Raises an error if fixture counts/privileges are wrong.
SET ECHO OFF VERIFY OFF SERVEROUTPUT ON LINESIZE 220 PAGESIZE 60
WHENEVER SQLERROR EXIT SQL.SQLCODE ROLLBACK
SELECT banner FROM v$version WHERE banner LIKE 'Oracle%';
SELECT 'CUSTOMERS' object_name, COUNT(*) row_count FROM CG_SALES.CUSTOMERS
UNION ALL SELECT 'ORDERS', COUNT(*) FROM CG_SALES.ORDERS
UNION ALL SELECT 'DEPARTMENTS', COUNT(*) FROM CG_HR.DEPARTMENTS
UNION ALL SELECT 'EMPLOYEES', COUNT(*) FROM CG_HR.EMPLOYEES
UNION ALL SELECT 'SERVER_METRICS', COUNT(*) FROM SERVER_METRICS
UNION ALL SELECT 'TYPE_ZOO', COUNT(*) FROM CG_METRICS.TYPE_ZOO;
SELECT MIN(ts) oldest_utc, MAX(ts) newest_utc, COUNT(DISTINCT host) hosts FROM SERVER_METRICS;
SELECT id, integer_value, decimal_value, float_value, double_value,
       nvarchar_value, RAWTOHEX(raw_value) raw_hex,
       DBMS_LOB.GETLENGTH(blob_value) blob_bytes,
       DBMS_LOB.GETLENGTH(nclob_value) nclob_chars,
       intervalym_value, intervalds_value
FROM CG_METRICS.TYPE_ZOO ORDER BY id;
SELECT id, varchar_value, char_value, nchar_value,
       DBMS_LOB.SUBSTR(clob_value, 40, 1) clob_text,
       DBMS_LOB.SUBSTR(nclob_value, 40, 1) nclob_text,
       date_value, timestamp_value, timestamptz_value, timestampltz_value
FROM CG_METRICS.TYPE_ZOO ORDER BY id;
DECLARE
  n NUMBER;
BEGIN
  SELECT COUNT(*) INTO n FROM CG_METRICS.SERVER_METRICS;
  IF n != 507 THEN RAISE_APPLICATION_ERROR(-20002, 'Expected 507 metrics'); END IF;
  SELECT COUNT(*) INTO n FROM CG_SALES.ORDER_SUMMARY;
  IF n != 100 THEN RAISE_APPLICATION_ERROR(-20002, 'Expected 100 summaries'); END IF;
  SELECT COUNT(*) INTO n FROM CG_METRICS.TYPE_ZOO WHERE id = 2 AND integer_value IS NULL AND timestamp_value IS NULL;
  IF n != 1 THEN RAISE_APPLICATION_ERROR(-20002, 'Missing NULL row'); END IF;
  SELECT COUNT(*) INTO n FROM user_sys_privs WHERE privilege != 'CREATE SESSION';
  IF n != 0 THEN RAISE_APPLICATION_ERROR(-20002, 'Unexpected system privilege'); END IF;
  SELECT COUNT(*) INTO n FROM user_role_privs;
  IF n != 0 THEN RAISE_APPLICATION_ERROR(-20002, 'Unexpected role'); END IF;
  BEGIN
    EXECUTE IMMEDIATE 'INSERT INTO CG_METRICS.TYPE_ZOO (id) VALUES (9999)';
    ROLLBACK;
    RAISE_APPLICATION_ERROR(-20003, 'Read-only user was allowed to INSERT');
  EXCEPTION WHEN OTHERS THEN
    -- 26ai can report ORA-41900 instead of the older ORA-01031.
    IF SQLCODE NOT IN (-1031, -41900) THEN RAISE; END IF;
  END;
  DBMS_OUTPUT.PUT_LINE('PASS: counts, view, synonym, NULLs, least privileges and denied INSERT');
END;
/
