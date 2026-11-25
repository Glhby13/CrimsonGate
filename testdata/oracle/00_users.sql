-- Author / Agent: Codex
-- Run as SYSDBA/admin in the target database (11g) or PDB (12c+).
SET ECHO OFF VERIFY OFF SERVEROUTPUT ON
WHENEVER SQLERROR EXIT SQL.SQLCODE ROLLBACK
DECLARE
  cg_password VARCHAR2(128) := '&cg_password';
  ro_password VARCHAR2(128) := '&ro_password';
  PROCEDURE ensure_user(p_user VARCHAR2, p_password VARCHAR2, p_owner BOOLEAN) IS
    n NUMBER;
  BEGIN
    IF NOT REGEXP_LIKE(p_password, '^[A-Za-z][A-Za-z0-9_#]{11,62}$', 'c') THEN
      RAISE_APPLICATION_ERROR(-20001, 'Passwords must be 12-63 ASCII letters/digits/_/#, starting with a letter');
    END IF;
    IF DBMS_DB_VERSION.VERSION <= 11 AND LENGTHB(p_password) > 30 THEN
      RAISE_APPLICATION_ERROR(-20001, 'Oracle 11g passwords must not exceed 30 bytes');
    END IF;
    SELECT COUNT(*) INTO n FROM all_users WHERE username = p_user;
    IF n = 0 THEN
      EXECUTE IMMEDIATE 'CREATE USER ' || p_user || ' IDENTIFIED BY "' || p_password || '" DEFAULT TABLESPACE USERS';
    ELSE
      EXECUTE IMMEDIATE 'ALTER USER ' || p_user || ' IDENTIFIED BY "' || p_password || '" ACCOUNT UNLOCK';
    END IF;
    IF p_owner THEN
      -- Schema owners never log in (scripts run as SYSDBA): keep them locked, no CREATE SESSION.
      EXECUTE IMMEDIATE 'ALTER USER ' || p_user || ' QUOTA 30M ON USERS ACCOUNT LOCK';
    ELSE
      EXECUTE IMMEDIATE 'GRANT CREATE SESSION TO ' || p_user;
    END IF;
  END;
BEGIN
  ensure_user('CG_SALES', cg_password, TRUE);
  ensure_user('CG_HR', cg_password, TRUE);
  ensure_user('CG_METRICS', cg_password, TRUE);
  ensure_user('GRAFANA_RO', ro_password, FALSE);
END;
/
-- Direct fixed-view grant, not SELECT_CATALOG_ROLE or SELECT ANY DICTIONARY.
-- SYSDBA can grant this. Other admins need grant authority on SYS.V_$VERSION.
GRANT SELECT ON SYS.V_$VERSION TO GRAFANA_RO;
UNDEFINE cg_password
UNDEFINE ro_password
