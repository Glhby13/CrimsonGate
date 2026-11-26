SET ECHO OFF VERIFY OFF SERVEROUTPUT ON
WHENEVER SQLERROR EXIT SQL.SQLCODE ROLLBACK
ALTER SESSION SET TIME_ZONE = '+00:00';
ALTER SESSION SET NLS_NUMERIC_CHARACTERS = '.,';
DECLARE
  anchor_ts TIMESTAMP(6) := SYS_EXTRACT_UTC(SYSTIMESTAMP);
  bytes_blob BLOB;
  bytes_raw RAW(16) := HEXTORAW('000102037F80FEFF');
BEGIN
  DELETE FROM CG_SALES.ORDERS;
  DELETE FROM CG_SALES.CUSTOMERS;
  DELETE FROM CG_HR.EMPLOYEES;
  DELETE FROM CG_HR.DEPARTMENTS;
  DELETE FROM CG_METRICS.SERVER_METRICS;
  DELETE FROM CG_METRICS.TYPE_ZOO;
  FOR i IN 1..100 LOOP
    INSERT INTO CG_SALES.CUSTOMERS VALUES
      (i, 'Customer ' || TO_CHAR(i, 'FM000'),
       CASE MOD(i, 3) WHEN 0 THEN 'Jakarta' WHEN 1 THEN 'Bandung' ELSE 'Surabaya' END,
       'customer' || TO_CHAR(i, 'FM000') || '@example.invalid');
    INSERT INTO CG_SALES.ORDERS VALUES
      (i, i, anchor_ts - NUMTODSINTERVAL(MOD(i, 168), 'HOUR'), i * 1250.25,
       CASE MOD(i, 3) WHEN 0 THEN 'PAID' WHEN 1 THEN 'PENDING' ELSE 'SHIPPED' END);
    INSERT INTO CG_HR.DEPARTMENTS VALUES (i, 'Department ' || TO_CHAR(i, 'FM000'));
    INSERT INTO CG_HR.EMPLOYEES VALUES
      (i, i, UNISTR('Karyawan ') || TO_NCHAR(i), DATE '2020-01-01' + i, 5000000 + i * 12500);
  END LOOP;
  -- Three hosts, hourly, from exactly 7 days ago through the load instant: 507 rows.
  FOR h IN 1..3 LOOP
    FOR hour_ago IN 0..168 LOOP
      INSERT INTO CG_METRICS.SERVER_METRICS VALUES
        (anchor_ts - NUMTODSINTERVAL(hour_ago, 'HOUR'), 'server-' || h,
         MOD(hour_ago * 7 + h * 11, 9500) / 100,
         1073741824 + MOD(hour_ago * 13 + h * 17, 1024) * 1048576);
    END LOOP;
  END LOOP;
  INSERT INTO CG_METRICS.TYPE_ZOO VALUES (
    1, 42, 12345.678901, TO_BINARY_FLOAT('3.25'), TO_BINARY_DOUBLE('6.125'),
    'Bahasa Indonesia: selamat pagi', UNISTR('Indonesia: selamat pagi \D83D\DE80'),
    'CG', UNISTR('A\03A9'), TO_CLOB('Teks panjang Indonesia'),
    TO_NCLOB(UNISTR('Selamat datang \D83D\DE80')), EMPTY_BLOB(), bytes_raw,
    DATE '2024-01-02', TIMESTAMP '2024-01-02 03:04:05.123456',
    TO_TIMESTAMP_TZ('2024-01-02 10:04:05.123456 +07:00', 'YYYY-MM-DD HH24:MI:SS.FF6 TZH:TZM'),
    TO_TIMESTAMP_TZ('2024-01-02 03:04:05.123456 +00:00', 'YYYY-MM-DD HH24:MI:SS.FF6 TZH:TZM'),
    INTERVAL '2-3' YEAR TO MONTH, INTERVAL '4 05:06:07.123456' DAY TO SECOND
  ) RETURNING blob_value INTO bytes_blob;
  DBMS_LOB.WRITEAPPEND(bytes_blob, UTL_RAW.LENGTH(bytes_raw), bytes_raw);
  -- Explicit NULL-only row to test every nullable type and a negative-number row.
  INSERT INTO CG_METRICS.TYPE_ZOO (id) VALUES (2);
  INSERT INTO CG_METRICS.TYPE_ZOO (id, integer_value, decimal_value, nvarchar_value)
    VALUES (3, -7, -0.000001, UNISTR('Terima kasih \00E9 \4E2D\6587 \D83D\DE00'));
  COMMIT;
  DBMS_OUTPUT.PUT_LINE('Loaded: 100 customers/orders/departments/employees, 507 metrics, 3 type rows.');
END;
/
