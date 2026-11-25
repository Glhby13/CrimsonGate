-- Author / Agent: Codex
-- DESTRUCTIVE: removes the four demo accounts and ALL objects they own.
SET ECHO OFF VERIFY OFF SERVEROUTPUT ON
WHENEVER SQLERROR EXIT SQL.SQLCODE ROLLBACK
DECLARE
  PROCEDURE drop_demo(p_user VARCHAR2) IS
  BEGIN
    EXECUTE IMMEDIATE 'DROP USER ' || p_user || ' CASCADE';
  EXCEPTION WHEN OTHERS THEN
    IF SQLCODE != -1918 THEN RAISE; END IF;
  END;
BEGIN
  drop_demo('GRAFANA_RO');
  drop_demo('CG_SALES');
  drop_demo('CG_HR');
  drop_demo('CG_METRICS');
END;
/
